package device

import (
	"errors"
	"strings"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestStore() (*Store, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	s := NewStore()
	s.now = c.now
	return s, c
}

func TestFlow(t *testing.T) {
	s, c := newTestStore()
	dc, uc, exp, err := s.Start("Quest Reader")
	if err != nil {
		t.Fatal(err)
	}
	if len(uc) != 8 || strings.Trim(uc, userCodeAlphabet) != "" {
		t.Errorf("user code %q", uc)
	}
	if !exp.Equal(c.t.Add(10 * time.Minute)) {
		t.Errorf("expires %v", exp)
	}
	if _, err := s.Poll(dc); !errors.Is(err, ErrPending) {
		t.Fatalf("first poll: %v", err)
	}
	c.t = c.t.Add(time.Second)
	if _, err := s.Poll(dc); !errors.Is(err, ErrSlowDown) {
		t.Errorf("fast poll: %v", err)
	}

	req, err := s.Lookup(strings.ToLower(FormatUserCode(uc)))
	if err != nil || req.ClientName != "Quest Reader" {
		t.Fatalf("lookup: %v %+v", err, req)
	}
	var gotName string
	if err := s.Approve(uc, func(name string) (Credentials, error) {
		gotName = name
		return Credentials{Username: "alice", Password: "pw"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotName != "Quest Reader" {
		t.Errorf("issue name %q", gotName)
	}
	if _, err := s.Lookup(uc); !errors.Is(err, ErrNotFound) {
		t.Errorf("lookup after approve: %v", err)
	}
	cred, err := s.Poll(dc)
	if err != nil || *cred != (Credentials{"alice", "pw"}) {
		t.Fatalf("poll after approve: %v %+v", err, cred)
	}
	// 資格情報は 1 回しか渡さない
	if _, err := s.Poll(dc); !errors.Is(err, ErrExpired) {
		t.Errorf("second poll: %v", err)
	}
}

func TestExpiry(t *testing.T) {
	s, c := newTestStore()
	dc, uc, _, _ := s.Start("x")
	c.t = c.t.Add(11 * time.Minute)
	if _, err := s.Lookup(uc); !errors.Is(err, ErrNotFound) {
		t.Errorf("lookup: %v", err)
	}
	if _, err := s.Poll(dc); !errors.Is(err, ErrExpired) {
		t.Errorf("poll: %v", err)
	}
}

func TestApproveFailureKeepsPending(t *testing.T) {
	s, _ := newTestStore()
	_, uc, _, _ := s.Start("x")
	if err := s.Approve(uc, func(string) (Credentials, error) { return Credentials{}, errors.New("db") }); err == nil {
		t.Fatal("expected error")
	}
	if _, err := s.Lookup(uc); err != nil {
		t.Errorf("should still be pending: %v", err)
	}
}

func TestUnknownDeviceCode(t *testing.T) {
	s, _ := newTestStore()
	if _, err := s.Poll("nope"); !errors.Is(err, ErrExpired) {
		t.Errorf("poll: %v", err)
	}
}

func TestMaxPending(t *testing.T) {
	s, _ := newTestStore()
	s.MaxPending = 2
	s.Start("a")
	s.Start("b")
	if _, _, _, err := s.Start("c"); !errors.Is(err, ErrBusy) {
		t.Errorf("third start: %v", err)
	}
}

func TestSanitizeClientName(t *testing.T) {
	if got := SanitizeClientName("  \x00Quest\n 3 "); got != "Quest 3" {
		t.Errorf("got %q", got)
	}
	if got := SanitizeClientName(""); got != "OPDS アプリ" {
		t.Errorf("empty: %q", got)
	}
	if got := []rune(SanitizeClientName(strings.Repeat("あ", 100))); len(got) != 40 {
		t.Errorf("len %d", len(got))
	}
}

func TestNormalizeUserCode(t *testing.T) {
	if got := NormalizeUserCode(" bcdf-ghjk "); got != "BCDFGHJK" {
		t.Errorf("got %q", got)
	}
}
