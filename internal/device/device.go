// Package device はキーボード入力が苦手な端末 (Meta Quest など) 向けに、
// OAuth 2.0 Device Authorization Grant (RFC 8628) と同じ流れでアプリパスワードを渡す。
//
//  1. 端末が POST /api/device/code で device_code と user_code を受け取り、user_code を画面に出す。
//  2. 利用者が PC やスマホで /device を開いてログインし、user_code を入力して承認する。
//     承認時にその端末用のアプリパスワードを発行する。
//  3. 端末は POST /api/device/token を interval 秒ごとに呼び、承認後に OPDS ユーザー名と
//     アプリパスワードを 1 回だけ受け取る。
//
// 認可待ちの状態は短命 (既定 10 分) なのでメモリにだけ持つ。再起動すると端末はやり直しになる。
package device

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
)

// 端末への応答で使うエラー (RFC 8628 3.5 の error コード)。
var (
	ErrPending  = errors.New("authorization_pending")
	ErrSlowDown = errors.New("slow_down")
	ErrExpired  = errors.New("expired_token")
	ErrDenied   = errors.New("access_denied")
	// ErrNotFound は user_code に一致する認可待ちがないことを表す。
	ErrNotFound = errors.New("device code not found")
	// ErrBusy は認可待ちが多すぎて新しく受け付けられないことを表す。
	ErrBusy = errors.New("too many pending device authorizations")
)

// user_code に使う文字。読み間違えやすい文字と母音 (単語になるのを避ける) を除く (RFC 8628 6.1)。
const userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

const userCodeLen = 8

type status int

const (
	statusPending status = iota
	statusApproved
	statusDenied
)

type grant struct {
	userCode   string
	clientName string
	expires    time.Time
	lastPoll   time.Time
	status     status
	username   string
	password   string
}

// Request は承認画面に出す認可待ちの情報。
type Request struct {
	UserCode   string
	ClientName string
	Expires    time.Time
}

// Credentials は承認時に発行した資格情報。
type Credentials struct {
	Username string
	Password string
}

// Store は認可待ちを保持する。
type Store struct {
	TTL        time.Duration
	Interval   time.Duration
	MaxPending int

	mu       sync.Mutex
	byDevice map[[32]byte]*grant
	byUser   map[string][32]byte
	now      func() time.Time
}

// NewStore は既定値 (有効期限 10 分、ポーリング間隔 5 秒、同時 1000 件まで) の Store を作る。
func NewStore() *Store {
	return &Store{
		TTL: 10 * time.Minute, Interval: 5 * time.Second, MaxPending: 1000,
		byDevice: map[[32]byte]*grant{}, byUser: map[string][32]byte{}, now: time.Now,
	}
}

func hashDeviceCode(code string) [32]byte { return sha256.Sum256([]byte(code)) }

func randomUserCode() (string, error) {
	b := make([]byte, userCodeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, userCodeLen)
	for i, v := range b {
		// 256 は 20 で割り切れないので偏りを避けるため棄却法を使う。
		for v >= 240 {
			var one [1]byte
			if _, err := rand.Read(one[:]); err != nil {
				return "", err
			}
			v = one[0]
		}
		out[i] = userCodeAlphabet[int(v)%len(userCodeAlphabet)]
	}
	return string(out), nil
}

// FormatUserCode は表示用に XXXX-XXXX の形にする。
func FormatUserCode(code string) string {
	if len(code) != userCodeLen {
		return code
	}
	return code[:4] + "-" + code[4:]
}

// NormalizeUserCode は入力された user_code を大文字にし、区切りや空白を取り除く。
func NormalizeUserCode(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SanitizeClientName は端末が名乗る名前を表示とアプリパスワード名に使える形にする。
func SanitizeClientName(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		}
	}
	name := []rune(b.String())
	if len(name) > 40 {
		name = name[:40]
	}
	if len(name) == 0 {
		return "OPDS アプリ"
	}
	return string(name)
}

func (s *Store) purgeLocked() {
	now := s.now()
	for h, g := range s.byDevice {
		if now.After(g.expires) {
			delete(s.byDevice, h)
			delete(s.byUser, g.userCode)
		}
	}
}

// Start は新しい認可待ちを作り、端末に返す device_code と user_code を返す。
func (s *Store) Start(clientName string) (deviceCode, userCode string, expires time.Time, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", time.Time{}, err
	}
	deviceCode = base64.RawURLEncoding.EncodeToString(raw)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeLocked()
	if len(s.byDevice) >= s.MaxPending {
		return "", "", time.Time{}, ErrBusy
	}
	for range 10 {
		userCode, err = randomUserCode()
		if err != nil {
			return "", "", time.Time{}, err
		}
		if _, dup := s.byUser[userCode]; !dup {
			break
		}
	}
	if _, dup := s.byUser[userCode]; dup {
		return "", "", time.Time{}, ErrBusy
	}
	expires = s.now().Add(s.TTL)
	h := hashDeviceCode(deviceCode)
	s.byDevice[h] = &grant{userCode: userCode, clientName: SanitizeClientName(clientName), expires: expires}
	s.byUser[userCode] = h
	return deviceCode, userCode, expires, nil
}

func (s *Store) pendingLocked(userCode string) (*grant, error) {
	s.purgeLocked()
	h, ok := s.byUser[NormalizeUserCode(userCode)]
	if !ok {
		return nil, ErrNotFound
	}
	g := s.byDevice[h]
	if g == nil || g.status != statusPending {
		return nil, ErrNotFound
	}
	return g, nil
}

// Lookup は承認画面のために、まだ承認も拒否もされていない認可待ちを探す。
func (s *Store) Lookup(userCode string) (*Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, err := s.pendingLocked(userCode)
	if err != nil {
		return nil, err
	}
	return &Request{UserCode: g.userCode, ClientName: g.clientName, Expires: g.expires}, nil
}

// Approve は認可待ちを承認する。issue は端末名を受け取り、その端末用の資格情報を発行する。
// issue はロックの外で呼ぶ (DB にアクセスするため)。
func (s *Store) Approve(userCode string, issue func(clientName string) (Credentials, error)) error {
	s.mu.Lock()
	g, err := s.pendingLocked(userCode)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	// 二重承認でアプリパスワードが 2 つ発行されないよう、先に状態を変えておく。
	g.status = statusApproved
	name := g.clientName
	s.mu.Unlock()

	cred, err := issue(name)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		g.status = statusPending
		return err
	}
	g.username, g.password = cred.Username, cred.Password
	return nil
}

// Deny は認可待ちを拒否する。
func (s *Store) Deny(userCode string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, err := s.pendingLocked(userCode)
	if err != nil {
		return err
	}
	g.status = statusDenied
	return nil
}

// Poll は端末からの問い合わせに答える。承認済みなら資格情報を返して認可待ちを消す (1 回限り)。
func (s *Store) Poll(deviceCode string) (*Credentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := hashDeviceCode(deviceCode)
	g := s.byDevice[h]
	now := s.now()
	if g == nil || now.After(g.expires) {
		if g != nil {
			delete(s.byDevice, h)
			delete(s.byUser, g.userCode)
		}
		return nil, ErrExpired
	}
	switch g.status {
	case statusDenied:
		delete(s.byDevice, h)
		delete(s.byUser, g.userCode)
		return nil, ErrDenied
	case statusApproved:
		if g.password == "" {
			// 発行処理の途中
			return nil, ErrPending
		}
		delete(s.byDevice, h)
		delete(s.byUser, g.userCode)
		return &Credentials{Username: g.username, Password: g.password}, nil
	}
	if !g.lastPoll.IsZero() && now.Sub(g.lastPoll) < s.Interval {
		g.lastPoll = now
		return nil, ErrSlowDown
	}
	g.lastPoll = now
	return nil, ErrPending
}
