package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/device"
)

// deviceView は device.html に渡す内容。
type deviceView struct {
	Code    string
	Request *device.Request
	Done    string // "approved" / "denied"
}

func (h *Handler) devicePage(w http.ResponseWriter, r *http.Request, status int, v deviceView, errMsg string) {
	h.render(w, r, status, "device", pageData{Error: errMsg, Data: v})
}

// deviceLimited は user_code の総当たりを防ぐため、ユーザー毎の入力ミスを数える。
func (h *Handler) deviceLimited(u *auth.User) bool {
	return h.DeviceLimiter != nil && h.DeviceLimiter.Blocked("user:"+strconv.FormatInt(u.ID, 10))
}

func (h *Handler) deviceMiss(u *auth.User) {
	if h.DeviceLimiter != nil {
		h.DeviceLimiter.Fail("user:" + strconv.FormatInt(u.ID, 10))
	}
}

// deviceLookup は user_code を探して確認画面か入力画面を出す。
func (h *Handler) deviceLookup(w http.ResponseWriter, r *http.Request, code string) {
	u := auth.UserFrom(r.Context())
	if h.deviceRejectLimited(w, r, u) {
		return
	}
	req, err := h.Devices.Lookup(code)
	if err != nil {
		h.deviceMiss(u)
		h.devicePage(w, r, http.StatusNotFound, deviceView{Code: code},
			"コードが見つかりません。期限 (10 分) が切れていないか、端末に表示されたコードと同じか確かめてください。")
		return
	}
	h.devicePage(w, r, http.StatusOK, deviceView{Code: device.FormatUserCode(req.UserCode), Request: req}, "")
}

func (h *Handler) deviceForm(w http.ResponseWriter, r *http.Request) {
	if code := r.URL.Query().Get("code"); code != "" {
		h.deviceLookup(w, r, code)
		return
	}
	h.devicePage(w, r, http.StatusOK, deviceView{}, "")
}

func (h *Handler) deviceSubmit(w http.ResponseWriter, r *http.Request) {
	h.deviceLookup(w, r, r.PostFormValue("code"))
}

// deviceRejectLimited は制限中なら 429 を返して true を返す。
func (h *Handler) deviceRejectLimited(w http.ResponseWriter, r *http.Request, u *auth.User) bool {
	if !h.deviceLimited(u) {
		return false
	}
	h.devicePage(w, r, http.StatusTooManyRequests, deviceView{}, "コードの入力ミスが続いたため、しばらく受け付けません。10 分ほど待ってから試してください。")
	return true
}

func (h *Handler) deviceApprove(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if h.deviceRejectLimited(w, r, u) {
		return
	}
	code := r.PostFormValue("code")
	err := h.Devices.Approve(code, func(clientName string) (device.Credentials, error) {
		pw, err := h.Auth.CreateAppPassword(r.Context(), u.ID, clientName+" (コードで接続)")
		if err != nil {
			return device.Credentials{}, err
		}
		return device.Credentials{Username: u.OPDSUsername, Password: pw}, nil
	})
	if err != nil {
		if errors.Is(err, device.ErrNotFound) {
			h.deviceMiss(u)
			h.devicePage(w, r, http.StatusNotFound, deviceView{}, "コードの期限が切れたか、すでに処理されています。端末で最初からやり直してください。")
			return
		}
		h.fail(w, err)
		return
	}
	h.Logger.Info("device approved", "user", u.ID)
	h.devicePage(w, r, http.StatusOK, deviceView{Done: "approved"}, "")
}

func (h *Handler) deviceDeny(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	if h.deviceRejectLimited(w, r, u) {
		return
	}
	if err := h.Devices.Deny(r.PostFormValue("code")); err != nil {
		if !errors.Is(err, device.ErrNotFound) {
			h.fail(w, err)
			return
		}
		h.deviceMiss(u)
		h.devicePage(w, r, http.StatusNotFound, deviceView{}, "コードの期限が切れたか、すでに処理されています。")
		return
	}
	h.devicePage(w, r, http.StatusOK, deviceView{Done: "denied"}, "")
}
