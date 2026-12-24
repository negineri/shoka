package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/smbfs"
)

func (h *Handler) sources(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	srcs, err := h.Lib.ListSources(r.Context(), u.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	scanning := map[int64]bool{}
	for _, s := range srcs {
		if h.Lib.IsScanning(s.ID) {
			scanning[s.ID] = true
		}
	}
	h.render(w, r, http.StatusOK, "sources", pageData{Data: map[string]any{
		"Sources":     srcs,
		"Scanning":    scanning,
		"HasScanning": len(scanning) > 0,
	}})
}

type sourceStatusJSON struct {
	ID             int64  `json:"id"`
	BookCount      int    `json:"bookCount"`
	Scanning       bool   `json:"scanning"`
	LastScanAt     string `json:"lastScanAt"`
	LastScanStatus string `json:"lastScanStatus"`
	LastError      string `json:"lastError"`
}

func (h *Handler) sourcesStatus(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	srcs, err := h.Lib.ListSources(r.Context(), u.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]sourceStatusJSON, 0, len(srcs))
	for _, s := range srcs {
		out = append(out, sourceStatusJSON{
			ID:             s.ID,
			BookCount:      s.BookCount,
			Scanning:       h.Lib.IsScanning(s.ID),
			LastScanAt:     fmtTime(s.LastScanAt),
			LastScanStatus: s.LastScanStatus,
			LastError:      s.LastError,
		})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		h.Logger.Warn("encode sources status", "err", err)
	}
}

type sourceForm struct {
	Name, Host, Share, BasePath, SMBUser, SMBDomain, Password string
	Port                                                      int
	Enabled, SkipTest                                         bool
}

// source は入力内容をソースの設定にする (パスワードは含まない)。
func (f sourceForm) source(userID, id int64) *library.Source {
	return &library.Source{ID: id, UserID: userID, Name: f.Name, Host: f.Host, Port: f.Port, Share: f.Share,
		BasePath: f.BasePath, SMBUser: f.SMBUser, SMBDomain: f.SMBDomain, Enabled: f.Enabled}
}

// smbConfig は接続テストに使う設定を返す。
func (f sourceForm) smbConfig(password string) smbfs.Config {
	return smbfs.Config{Host: f.Host, Port: f.Port, Share: f.Share, BasePath: f.BasePath,
		User: f.SMBUser, Domain: f.SMBDomain, Password: password}
}

// renderSourceForm は入力画面を表示する。パスワードは画面に戻さない。
func (h *Handler) renderSourceForm(w http.ResponseWriter, r *http.Request, status int, id int64, f sourceForm, errMsg string) {
	f.Password = ""
	h.render(w, r, status, "source_form", pageData{Error: errMsg, Data: map[string]any{"ID": id, "Form": f}})
}

func (h *Handler) newSource(w http.ResponseWriter, r *http.Request) {
	h.renderSourceForm(w, r, http.StatusOK, 0, sourceForm{Port: 445, Enabled: true}, "")
}

func (h *Handler) editSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	s, err := h.Lib.GetSource(r.Context(), u.ID, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.renderSourceForm(w, r, http.StatusOK, id, sourceForm{Name: s.Name, Host: s.Host, Port: s.Port, Share: s.Share,
		BasePath: s.BasePath, SMBUser: s.SMBUser, SMBDomain: s.SMBDomain, Enabled: s.Enabled}, "")
}

func parseSourceForm(r *http.Request) (sourceForm, error) {
	f := sourceForm{
		Name:      strings.TrimSpace(r.PostFormValue("name")),
		Host:      strings.TrimSpace(r.PostFormValue("host")),
		Share:     strings.Trim(strings.TrimSpace(r.PostFormValue("share")), `\/`),
		SMBUser:   strings.TrimSpace(r.PostFormValue("smb_user")),
		SMBDomain: strings.TrimSpace(r.PostFormValue("smb_domain")),
		Password:  r.PostFormValue("password"),
		Enabled:   r.PostFormValue("enabled") != "",
		SkipTest:  r.PostFormValue("skip_test") != "",
	}
	var errs []string
	port, err := strconv.Atoi(r.PostFormValue("port"))
	if err != nil || port < 1 || port > 65535 {
		errs = append(errs, "ポート番号が不正です")
		port = 445
	}
	f.Port = port
	bp, err := smbfs.CleanRel(strings.TrimSpace(r.PostFormValue("base_path")))
	if err != nil {
		errs = append(errs, "フォルダに「..」は使えません")
	}
	f.BasePath = bp
	if f.Name == "" || len([]rune(f.Name)) > 64 {
		errs = append(errs, "表示名は 1〜64 文字で入力してください")
	}
	if f.Host == "" || strings.ContainsAny(f.Host, `/\ @`) {
		errs = append(errs, "SMB サーバーが不正です")
	}
	if f.Share == "" || strings.ContainsAny(f.Share, `/\`) {
		errs = append(errs, "共有名が不正です (共有名のみを入力し、フォルダは「共有内のフォルダ」に入力してください)")
	}
	if f.SMBUser == "" {
		errs = append(errs, "ユーザー名を入力してください")
	}
	if len(errs) > 0 {
		return f, errors.New(strings.Join(errs, " / "))
	}
	return f, nil
}

func (h *Handler) saveSource(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := auth.UserFrom(ctx)
	var id int64
	var existing *library.Source // 新規作成なら nil
	if r.PathValue("id") != "" {
		var ok bool
		if id, ok = pathID(w, r); !ok {
			return
		}
		var err error
		if existing, err = h.Lib.GetSource(ctx, u.ID, id); err != nil {
			h.fail(w, err)
			return
		}
	}
	f, err := parseSourceForm(r)
	if err == nil {
		err = h.Lib.CheckHost(f.Host)
	}
	if err == nil && existing == nil && f.Password == "" {
		err = errors.New("パスワードを入力してください")
	}
	if err != nil {
		h.renderSourceForm(w, r, http.StatusBadRequest, id, f, err.Error())
		return
	}

	password := f.Password
	if password == "" {
		// 接続テストを省略する場合も、保存済みのパスワードを復号できることは確かめる。
		cfg, err := h.Lib.SMBConfig(existing)
		if err != nil {
			h.fail(w, err)
			return
		}
		password = cfg.Password
	}
	if !f.SkipTest {
		if err := h.testConnection(ctx, f.smbConfig(password)); err != nil {
			h.renderSourceForm(w, r, http.StatusBadRequest, id, f, "SMB に接続できませんでした: "+err.Error())
			return
		}
	}
	if id, err = h.storeSource(ctx, f.source(u.ID, id), f.Password); err != nil {
		h.fail(w, err)
		return
	}
	h.Logger.Info("source saved", "user", u.ID, "source", id)
	if saved, err := h.Lib.GetSource(ctx, u.ID, id); err == nil && saved.Enabled {
		h.Lib.TriggerScan(saved)
	}
	http.Redirect(w, r, "/settings/sources?msg=source-saved", http.StatusSeeOther)
}

func (h *Handler) testConnection(ctx context.Context, c smbfs.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return h.Lib.TestConnection(ctx, c)
}

// storeSource はソースを作成 (src.ID が 0 の場合) または更新し、その ID を返す。password が空なら既存のものを維持する。
func (h *Handler) storeSource(ctx context.Context, src *library.Source, password string) (id int64, err error) {
	id = src.ID
	if id == 0 {
		id, err = h.Lib.CreateSource(ctx, src)
	} else {
		err = h.Lib.UpdateSource(ctx, src)
	}
	if err != nil || password == "" {
		return id, err
	}
	enc, err := h.Lib.SealPassword(id, password)
	if err != nil {
		return id, err
	}
	return id, h.Lib.SetSourcePassword(ctx, src.UserID, id, enc)
}

func (h *Handler) deleteSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.Lib.DeleteSourceAndCovers(r.Context(), u.ID, id); err != nil {
		h.fail(w, err)
		return
	}
	h.Logger.Info("source deleted", "user", u.ID, "source", id)
	http.Redirect(w, r, "/settings/sources?msg=source-deleted", http.StatusSeeOther)
}

func (h *Handler) scanSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	src, err := h.Lib.GetSource(r.Context(), u.ID, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	trigger, msg := h.Lib.TriggerScan, "scan-started"
	if r.PostFormValue("force") == "1" {
		trigger, msg = h.Lib.TriggerForceScan, "force-scan-started"
	}
	if !trigger(src) {
		msg = "scan-running"
	}
	http.Redirect(w, r, "/settings/sources?msg="+msg, http.StatusSeeOther)
}
