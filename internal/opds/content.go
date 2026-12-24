package opds

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/meta"
)

func (h *Handler) pageImage(w http.ResponseWriter, r *http.Request) {
	pageNum, err := strconv.Atoi(r.PathValue("pageNumber"))
	if err != nil || pageNum < 0 {
		http.NotFound(w, r)
		return
	}
	uid := userID(r)
	b, err := h.Lib.GetBook(r.Context(), uid, r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	if b.PageCount <= 0 || pageNum >= b.PageCount {
		http.NotFound(w, r)
		return
	}
	opts := parsePSE(r).pageOptions()
	pg, err := h.Lib.GetPage(r.Context(), uid, b, pageNum, opts)
	if err != nil {
		if errors.Is(err, library.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		var tooLarge *meta.EntryTooLargeError
		if errors.As(err, &tooLarge) {
			h.Logger.Warn("page entry too large", "book", b.ID, "page", pageNum, "size", tooLarge.Size, "limit", tooLarge.Limit)
			h.serveTooLargePage(w, r, b, pageNum, tooLarge)
			return
		}
		h.Logger.Warn("get page", "book", b.ID, "page", pageNum, "err", err)
		http.Error(w, "failed to load page", http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodGet {
		if err := h.Lib.UpdateLastRead(r.Context(), uid, b.ID, pageNum+1); err != nil {
			h.Logger.Warn("update last read", "book", b.ID, "page", pageNum+1, "err", err)
		}
		h.Lib.PrefetchAround(uid, b, pageNum, opts)
	}
	w.Header().Set("Content-Type", pg.ContentType)
	if pg.Filename != "" {
		w.Header().Set("Content-Disposition", formatContentDisposition("inline", pg.Filename))
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, pg.Filename, b.MTime, bytes.NewReader(pg.Data))
}

// serveTooLargePage は上限を超えて配信できないページの代わりに、理由を描いた画像を返す
// (OPDS-PSE クライアントは画像以外の応答の内容を表示しないため)。
func (h *Handler) serveTooLargePage(w http.ResponseWriter, r *http.Request, b *library.Book, pageNum int, e *meta.EntryTooLargeError) {
	img, err := meta.RenderErrorPage(
		"FILE TOO LARGE",
		fmt.Sprintf("Page %d cannot be displayed.", pageNum+1),
		fmt.Sprintf("Size: %s", formatByteSize(e.Size)),
		fmt.Sprintf("Limit: %s", formatByteSize(e.Limit)),
	)
	if err != nil {
		h.Logger.Warn("render error page", "err", err)
		http.Error(w, "failed to load page", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", meta.MIMEJPEG)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "", b.MTime, bytes.NewReader(img))
}

func formatByteSize(n uint64) string {
	const mib = 1 << 20
	if n >= mib {
		if n%mib == 0 {
			return fmt.Sprintf("%d MiB", n/mib)
		}
		return fmt.Sprintf("%.1f MiB", float64(n)/mib)
	}
	const kib = 1 << 10
	if n >= kib {
		return fmt.Sprintf("%.1f KiB", float64(n)/kib)
	}
	return fmt.Sprintf("%d B", n)
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	b, err := h.Lib.GetBook(r.Context(), uid, r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	f, err := h.Lib.OpenBook(r.Context(), uid, b)
	if err != nil {
		h.Logger.Warn("open book", "book", b.ID, "err", err)
		http.Error(w, "failed to open the book on the storage server", http.StatusBadGateway)
		return
	}
	defer f.Close()
	name := path.Base(b.RelPath)
	w.Header().Set("Content-Type", b.MIME)
	w.Header().Set("Content-Disposition", ContentDisposition(name))
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, name, b.MTime, f)
}

func (h *Handler) cover(thumb bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := h.Lib.Covers().Path(userID(r), r.PathValue("id"), thumb)
		if p == "" {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(p) //nolint:gosec // Covers.Path は UUID 形式の ID のみ受け付ける
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			h.fail(w, err)
			return
		}
		w.Header().Set("Content-Type", meta.MIMEJPEG)
		w.Header().Set("Cache-Control", "private, max-age=604800")
		http.ServeContent(w, r, "", st.ModTime(), f)
	}
}

// ContentDisposition は日本語ファイル名に対応した attachment 用 Content-Disposition を作る (RFC 6266 / 5987)。
func ContentDisposition(name string) string {
	return formatContentDisposition("attachment", name)
}

func formatContentDisposition(disposition, name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	var enc strings.Builder
	for _, c := range []byte(name) {
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			enc.WriteByte(c)
		} else {
			fmt.Fprintf(&enc, "%%%02X", c)
		}
	}
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disposition, ascii, enc.String())
}
