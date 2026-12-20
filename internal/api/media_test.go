package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/priyan-ssh/ai-journal/internal/media"
	"github.com/priyan-ssh/ai-journal/internal/vault"
)

const (
	photoOne   = "01930000-0000-7000-8000-0000000000a1"
	photoTwo   = "01930000-0000-7000-8000-0000000000a2"
	photoThree = "01930000-0000-7000-8000-0000000000a3"
	camOwner   = "SECRET-CAMERA-OWNER-NAME"
	draftID    = "01930000-0000-7000-8000-0000000000d1"
	editorID   = "01930000-0000-7000-8000-0000000000e1"
)

// A lossless 48x32 WebP.
const webpB64 = "UklGRtgAAABXRUJQVlA4TMwAAAAvL8AHAE2ISRP22z+zESL6n7oLBWkbMPFve0eDQDbFJ2kJBJL8Kd+k/wEFAEzxeAaojSQJkoLdenZ2n3P3/4UeZjNs2zaSnKQd7da+tYz0U9O2EWQONx1/bMfhHWICPPC1L43PZKirq6urq66urq7g+xdg/cG/x0MvvF8YylRXV5+/lIGH7nsLWYuBMlYWshYDZawsZC0Gyu89+J2ykLUYKGNlIWsxUMbKQtZioIyVhazFQBorjazFQBorjazFQBorjazFQBorjazFQAI="

func testJPEG(t *testing.T, seed int, extra ...[]byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for y := range 48 {
		for x := range 64 {
			img.Set(x, y, color.RGBA{uint8(x*4 + seed), uint8(y * 5), uint8(seed * 9), 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	out := b.Bytes()
	// A comment with a secret in it, after SOI, and a trailer after EOI.
	com := append([]byte{0xFF, 0xFE, 0, byte(2 + len(camOwner))}, camOwner...)
	res := append(append(append([]byte{}, out[:2]...), com...), out[2:]...)
	for _, e := range extra {
		res = append(res, e...)
	}
	return res
}

func testPNG(t *testing.T) []byte {
	var b bytes.Buffer
	img := image.NewGray(image.Rect(0, 0, 20, 20))
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (e *env) upload(id, target string, body []byte) *httptest.ResponseRecorder {
	hr := httptest.NewRequest("POST", "/api/media?id="+id+"&"+target, bytes.NewReader(body))
	hr.Host = host
	hr.Header.Set(RequestHeader, RequestHeaderValue)
	hr.Header.Set("Content-Type", "application/octet-stream")
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, hr)
	return w
}

func (e *env) get(path string) *httptest.ResponseRecorder {
	return e.do(req{method: "GET", path: path})
}

type uploaded struct {
	Photo      mediaJSON       `json:"photo"`
	Duplicates []duplicateJSON `json:"duplicates"`
}

func (e *env) newEntry(t *testing.T) {
	t.Helper()
	if w := e.post(`{"id":"` + idOne + `","title":"t","content":"c"}`); w.Code != 201 {
		t.Fatal(w.Code, w.Body)
	}
}

func plainEnv(t *testing.T) *env {
	e, _ := newClockEnv(t, 0)
	e.vault("POST", "setup", `{"mode":"plain"}`)
	e.newEntry(t)
	return e
}

func encEnv(t *testing.T) *env {
	e, _ := newClockEnv(t, 0)
	e.twoStep(t, "setup", passA)
	e.newEntry(t)
	return e
}

func dirFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	for _, d := range []string{"media", "thumbs"} {
		es, _ := os.ReadDir(filepath.Join(dir, d))
		for _, e := range es {
			out = append(out, d+"/"+e.Name())
		}
	}
	return out
}

func TestUploadAndServe(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) *env{"plain": plainEnv, "encrypted": encEnv} {
		t.Run(name, func(t *testing.T) {
			e := mk(t)
			orig := testJPEG(t, 1, []byte("MOTION-PHOTO-TRAILER"))
			w := e.upload(photoOne, "entry_id="+idOne, orig)
			if w.Code != 201 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			u := decode[uploaded](t, w)
			if u.Photo.ID != photoOne || u.Photo.Width != 64 || u.Photo.Height != 48 || u.Photo.Mime != "image/jpeg" || u.Photo.HasLocation || len(u.Duplicates) != 0 {
				t.Errorf("%+v", u)
			}
			if got := len(dirFiles(t, e.dir)); got != 3 {
				t.Errorf("%d files on disk", got)
			}
			if name == "encrypted" {
				for _, f := range dirFiles(t, e.dir) {
					b, _ := os.ReadFile(filepath.Join(e.dir, f))
					if bytes.HasPrefix(b, []byte{0xFF, 0xD8}) || bytes.Contains(b, []byte("JFIF")) {
						t.Errorf("%s is readable", f)
					}
				}
			}
			for path, want := range map[string]string{"": "image/jpeg", "/screen": "image/jpeg", "/thumb": "image/jpeg"} {
				w := e.get("/api/media/" + photoOne + path)
				if w.Code != 200 || w.Header().Get("Content-Type") != want {
					t.Fatalf("%q: %d %s", path, w.Code, w.Header())
				}
				h := w.Header()
				if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" ||
					h.Get("Content-Disposition") != "inline" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
					t.Errorf("%q headers: %v", path, h)
				}
				if bytes.Contains(w.Body.Bytes(), []byte(camOwner)) || bytes.Contains(w.Body.Bytes(), []byte("MOTION-PHOTO")) {
					t.Errorf("%q still carries metadata", path)
				}
				if _, err := jpeg.Decode(bytes.NewReader(w.Body.Bytes())); err != nil {
					t.Errorf("%q: %v", path, err)
				}
			}
			// Listed under its entry, and nothing else says where it was stored.
			w = e.get("/api/media?entry_id=" + idOne)
			if w.Code != 200 || strings.Count(w.Body.String(), `"id"`) != 1 || strings.Contains(w.Body.String(), "lat") {
				t.Errorf("list: %d %s", w.Code, w.Body)
			}
			// Same id, same photo: a retry is answered, nothing is stored twice.
			if w := e.upload(photoOne, "entry_id="+idOne, orig); w.Code != 200 || len(dirFiles(t, e.dir)) != 3 {
				t.Errorf("retry: %d, %d files", w.Code, len(dirFiles(t, e.dir)))
			}
			if w := e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 7)); w.Code != 409 || errCode(t, w) != codePhotoIDTaken {
				t.Errorf("reused id: %d %s", w.Code, w.Body)
			}
			// Delete takes the files with it.
			if w := e.do(req{method: "DELETE", path: "/api/media/" + photoOne}); w.Code != 204 {
				t.Fatal(w.Code)
			}
			if f := dirFiles(t, e.dir); len(f) != 0 {
				t.Errorf("files left: %v", f)
			}
			if w := e.get("/api/media/" + photoOne); w.Code != 404 {
				t.Errorf("after delete: %d", w.Code)
			}
		})
	}
}

func TestOnlyJPEGPNGAndWebP(t *testing.T) {
	e := plainEnv(t)
	webp, _ := base64.StdEncoding.DecodeString(webpB64)
	for i, data := range [][]byte{testJPEG(t, 2), testPNG(t), webp} {
		name := []string{"jpeg", "png", "webp"}[i]
		if w := e.upload(fmt.Sprintf("01930000-0000-7000-8000-%012d", i+1), "entry_id="+idOne, data); w.Code != 201 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	jpg := testJPEG(t, 3)
	heic := append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c', 0, 0, 0, 0}, make([]byte, 40)...)
	renamed := heic // the name is never looked at, only the content
	for name, data := range map[string][]byte{
		"heic": heic, "heic named jpg": renamed, "gif": []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
		"svg": []byte("<svg xmlns='http://www.w3.org/2000/svg'/>"), "mp4": append([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, make([]byte, 40)...),
		"text": []byte("hello"), "empty": {}, "truncated jpeg": jpg[:len(jpg)/2], "tiff": []byte("II*\x00\x08\x00\x00\x00\x00\x00"),
	} {
		before := len(dirFiles(t, e.dir))
		w := e.upload(photoThree, "entry_id="+idOne, data)
		if w.Code < 400 || w.Code >= 500 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if got := len(dirFiles(t, e.dir)); got != before {
			t.Errorf("%s: a refused upload left files", name)
		}
		if name != "truncated jpeg" && name != "empty" && !strings.Contains(w.Body.String(), "JPEG, PNG or WebP") {
			t.Errorf("%s: message does not name the formats: %s", name, w.Body)
		}
	}
	if n := strings.Count(e.get("/api/media?entry_id="+idOne).Body.String(), `"id"`); n != 3 {
		t.Errorf("%d photos", n)
	}
}

func TestUploadRequestChecks(t *testing.T) {
	e := plainEnv(t)
	body := testJPEG(t, 1)
	base := func() *http.Request {
		hr := httptest.NewRequest("POST", "/api/media?id="+photoOne+"&entry_id="+idOne, bytes.NewReader(body))
		hr.Host = host
		hr.Header.Set(RequestHeader, RequestHeaderValue)
		hr.Header.Set("Content-Type", "application/octet-stream")
		return hr
	}
	do := func(mod func(*http.Request)) *httptest.ResponseRecorder {
		hr := base()
		mod(hr)
		w := httptest.NewRecorder()
		e.srv.Handler().ServeHTTP(w, hr)
		return w
	}
	for name, tc := range map[string]struct {
		mod  func(*http.Request)
		want int
	}{
		"no header":      {func(r *http.Request) { r.Header.Del(RequestHeader) }, 403},
		"cross-site":     {func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
		"bad origin":     {func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }, 403},
		"bad host":       {func(r *http.Request) { r.Host = "evil.example" }, 403},
		"json type":      {func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }, 415},
		"multipart":      {func(r *http.Request) { r.Header.Set("Content-Type", "multipart/form-data; boundary=x") }, 415},
		"no length":      {func(r *http.Request) { r.ContentLength = -1 }, 411},
		"too long":       {func(r *http.Request) { r.ContentLength = MaxUploadBytes + 1 }, 413},
		"no target":      {func(r *http.Request) { r.URL.RawQuery = "id=" + photoOne }, 400},
		"two targets":    {func(r *http.Request) { r.URL.RawQuery += "&draft_id=" + draftID }, 400},
		"bad id":         {func(r *http.Request) { r.URL.RawQuery = "id=../x&entry_id=" + idOne }, 400},
		"missing entry":  {func(r *http.Request) { r.URL.RawQuery = "id=" + photoOne + "&entry_id=" + idOne[:35] + "9" }, 404},
		"body too short": {func(r *http.Request) { r.ContentLength = int64(len(body)) + 10 }, 400},
	} {
		if w := do(tc.mod); w.Code != tc.want {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if f := dirFiles(t, e.dir); len(f) != 0 {
		t.Errorf("refused uploads left %v", f)
	}
	// A body longer than it said is refused, not cut.
	hr := base()
	hr.ContentLength = int64(len(body)) - 5
	w := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(w, hr)
	if w.Code != 400 && w.Code != 413 {
		t.Errorf("longer than said: %d", w.Code)
	}
}

func TestUploadWhileLocked(t *testing.T) {
	e := newEnv(t, false)
	if w := e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1)); w.Code != 423 || errCode(t, w) != codeLocked {
		t.Errorf("upload: %d %s", w.Code, w.Body)
	}
	if w := e.get("/api/media/" + photoOne); w.Code != 423 {
		t.Errorf("get: %d", w.Code)
	}
	if w := e.get("/api/media/" + photoOne + "/thumb"); w.Code != 423 {
		t.Errorf("thumb: %d", w.Code)
	}
}

func TestLockingStopsServingPhotos(t *testing.T) {
	e := encEnv(t)
	e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1))
	if w := e.get("/api/media/" + photoOne + "/thumb"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := e.vault("POST", "lock", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	for _, p := range []string{"", "/screen", "/thumb"} {
		if w := e.get("/api/media/" + photoOne + p); w.Code != 423 || w.Body.Len() > 200 {
			t.Errorf("%q after lock: %d", p, w.Code)
		}
	}
	if w := e.do(req{method: "DELETE", path: "/api/media/" + photoOne}); w.Code != 423 {
		t.Errorf("delete after lock: %d", w.Code)
	}
}

// What a damaged file does: a clean error, never partial bytes.
func TestDamagedPhotoFiles(t *testing.T) {
	for name, mk := range map[string]func(*testing.T) *env{"plain": plainEnv, "encrypted": encEnv} {
		t.Run(name, func(t *testing.T) {
			e := mk(t)
			e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1))
			e.upload(photoTwo, "entry_id="+idOne, testJPEG(t, 2))
			files := dirFiles(t, e.dir)
			if len(files) != 6 {
				t.Fatal(files)
			}
			victim := filepath.Join(e.dir, files[0])
			good, _ := os.ReadFile(victim)

			cases := map[string]func(){
				"changed byte": func() { b := append([]byte{}, good...); b[len(b)/2] ^= 0xFF; os.WriteFile(victim, b, 0o600) },
				"truncated":    func() { os.WriteFile(victim, good[:len(good)-30], 0o600) },
				"extended":     func() { os.WriteFile(victim, append(append([]byte{}, good...), 0), 0o600) },
				"empty":        func() { os.WriteFile(victim, nil, 0o600) },
				"missing":      func() { os.Remove(victim) },
			}
			for c, damage := range cases {
				damage()
				// Whichever of the three files it is, one request fails cleanly.
				failed := 0
				for _, p := range []string{"", "/screen", "/thumb"} {
					for _, id := range []string{photoOne, photoTwo} {
						w := e.get("/api/media/" + id + p)
						if w.Code == 200 {
							if _, _, err := image.DecodeConfig(bytes.NewReader(w.Body.Bytes())); err != nil {
								t.Errorf("%s: 200 with bytes that are no image", c)
							}
							continue
						}
						failed++
						code := errCode(t, w)
						if code != codePhotoDamaged && code != codePhotoMissing || strings.Contains(w.Body.String(), files[0]) || strings.Contains(w.Body.String(), e.dir) {
							t.Errorf("%s: %d %s", c, w.Code, w.Body)
						}
					}
				}
				if failed != 1 {
					t.Errorf("%s: %d requests failed, want 1", c, failed)
				}
				os.WriteFile(victim, good, 0o600)
			}
		})
	}
}

// Two encrypted files swapped: each is authentic but not for this photo.
func TestSwappedEncryptedFilesAreRefused(t *testing.T) {
	e := encEnv(t)
	e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1))
	e.upload(photoTwo, "entry_id="+idOne, testJPEG(t, 2))
	fs := dirFiles(t, e.dir)
	var thumbs []string
	for _, f := range fs {
		if strings.HasPrefix(f, "thumbs/") {
			thumbs = append(thumbs, filepath.Join(e.dir, f))
		}
	}
	a, _ := os.ReadFile(thumbs[0])
	b, _ := os.ReadFile(thumbs[1])
	os.WriteFile(thumbs[0], b, 0o600)
	os.WriteFile(thumbs[1], a, 0o600)
	// The rows still say what the old names held; a swapped file fails its hash or its AAD.
	bad := 0
	for _, id := range []string{photoOne, photoTwo} {
		for _, p := range []string{"/thumb", "/screen"} {
			if w := e.get("/api/media/" + id + p); w.Code != 200 {
				bad++
			}
		}
	}
	if bad < 2 {
		t.Errorf("only %d refusals after swapping two files", bad)
	}
}

func TestDraftPhotosLifecycle(t *testing.T) {
	e := plainEnv(t)
	put := func(seq int) *httptest.ResponseRecorder {
		return e.do(req{method: "PUT", path: "/api/drafts/" + draftID,
			body: fmt.Sprintf(`{"title":"","content":"words","entry_date":"2026-12-19","editor_id":"%s","seq":%d}`, editorID, seq)})
	}
	// No draft yet: the photo has nowhere to hang.
	if w := e.upload(photoOne, "draft_id="+draftID, testJPEG(t, 1)); w.Code != 404 || errCode(t, w) != codeDraftGone {
		t.Fatalf("no draft: %d %s", w.Code, w.Body)
	}
	if len(dirFiles(t, e.dir)) != 0 {
		t.Fatal("files left for a refused photo")
	}
	put(1)
	if w := e.upload(photoOne, "draft_id="+draftID, testJPEG(t, 1)); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.get("/api/drafts"); !strings.Contains(w.Body.String(), `"photo_count":1`) {
		t.Errorf("drafts: %s", w.Body)
	}
	// Discarding is refused until the owner has agreed.
	if w := e.do(req{method: "DELETE", path: "/api/drafts/" + draftID}); w.Code != 409 || errCode(t, w) != codeDraftPhotos {
		t.Errorf("discard: %d %s", w.Code, w.Body)
	}
	if len(dirFiles(t, e.dir)) != 3 {
		t.Error("files vanished")
	}
	// Publish: the photo follows the text.
	newID := "01930000-0000-7000-8000-0000000000f1"
	w := e.do(req{method: "POST", path: "/api/drafts/" + draftID + "/publish",
		body: fmt.Sprintf(`{"title":"","content":"words","entry_date":"2026-12-19","editor_id":"%s","seq":2,"new_entry_id":"%s"}`, editorID, newID)})
	if w.Code != 201 {
		t.Fatalf("publish: %d %s", w.Code, w.Body)
	}
	if w := e.get("/api/media?entry_id=" + newID); strings.Count(w.Body.String(), `"id"`) != 1 {
		t.Errorf("photos of the entry: %s", w.Body)
	}
	if w := e.get("/api/media?draft_id=" + draftID); strings.Count(w.Body.String(), `"id"`) != 0 {
		t.Errorf("photos left on the draft: %s", w.Body)
	}
	// Late upload to the published draft: draft_gone, so the client can retarget.
	if w := e.upload(photoTwo, "draft_id="+draftID, testJPEG(t, 2)); w.Code != 404 || errCode(t, w) != codeDraftGone {
		t.Errorf("late upload: %d %s", w.Code, w.Body)
	}
	// Deleting the entry deletes its photos, and their files.
	if w := e.do(req{method: "DELETE", path: "/api/entries/" + newID}); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if f := dirFiles(t, e.dir); len(f) != 0 {
		t.Errorf("files left after deleting the entry: %v", f)
	}
}

func TestDiscardDraftWithPhotos(t *testing.T) {
	e := plainEnv(t)
	e.do(req{method: "PUT", path: "/api/drafts/" + draftID,
		body: fmt.Sprintf(`{"title":"","content":"","entry_date":"2026-12-19","editor_id":"%s","seq":1}`, editorID)})
	e.upload(photoOne, "draft_id="+draftID, testJPEG(t, 1))
	if w := e.do(req{method: "DELETE", path: "/api/drafts/" + draftID + "?photos=delete"}); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f := dirFiles(t, e.dir); len(f) != 0 {
		t.Errorf("files left: %v", f)
	}
}

func TestDuplicatesWarnAndNeverBlock(t *testing.T) {
	e := plainEnv(t)
	img := testJPEG(t, 1)
	e.upload(photoOne, "entry_id="+idOne, img)
	w := e.upload(photoTwo, "entry_id="+idOne, img)
	if w.Code != 201 {
		t.Fatalf("a duplicate was refused: %d", w.Code)
	}
	u := decode[uploaded](t, w)
	if len(u.Duplicates) != 1 || !u.Duplicates[0].Exact || u.Duplicates[0].ID != photoOne {
		t.Errorf("duplicates: %+v", u.Duplicates)
	}
	// Same pixels, different bytes (metadata only): still exact, because the stored bytes are the same.
	w = e.upload(photoThree, "entry_id="+idOne, testJPEG(t, 1, []byte("trailer")))
	if u := decode[uploaded](t, w); len(u.Duplicates) < 1 || !u.Duplicates[0].Exact {
		t.Errorf("the same photo with a trailer: %+v", u.Duplicates)
	}
}

// Photos are never named in logs.
func TestLogsHaveNoPhotoDetails(t *testing.T) {
	e := encEnv(t)
	e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1))
	e.get("/api/media/" + photoOne + "/thumb")
	e.upload(photoTwo, "entry_id="+idOne, []byte("not an image"))
	e.do(req{method: "DELETE", path: "/api/media/" + photoOne})
	logs := e.logs.String()
	for _, bad := range []string{photoOne, photoTwo, camOwner, e.dir} {
		if strings.Contains(logs, bad) {
			t.Errorf("logs contain %q", bad)
		}
	}
	if !strings.Contains(logs, "/api/media") {
		t.Error("requests are not logged at all")
	}
}

func TestClearLocation(t *testing.T) {
	e := plainEnv(t)
	e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1))
	if w := e.do(req{method: "DELETE", path: "/api/media/" + photoOne + "/location"}); w.Code != 204 {
		t.Errorf("%d", w.Code)
	}
	if w := e.do(req{method: "DELETE", path: "/api/media/" + photoTwo + "/location"}); w.Code != 404 {
		t.Errorf("unknown: %d", w.Code)
	}
}

// What a crash cuts off is removed at the next start; files the database knows
// nothing about are not, because they may be photos newer than the database.
func TestStartupRemovesOnlyInterruptedUploads(t *testing.T) {
	e := plainEnv(t)
	if w := e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1)); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	kept := len(dirFiles(t, e.dir))
	cut := []media.NameRef{{Dir: "media", Name: strings.Repeat("a", 32)}, {Dir: "thumbs", Name: strings.Repeat("b", 32)}}
	_, st, release, err := e.vlt.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = st.ReserveFiles(t.Context(), cut)
	release()
	if err != nil {
		t.Fatal(err)
	}
	unknown := []string{"media/" + strings.Repeat("d", 32), "media/notes.txt"}
	for _, f := range append([]string{"media/" + cut[0].Name, "thumbs/" + cut[1].Name + ".tmp"}, unknown...) {
		if err := os.WriteFile(filepath.Join(e.dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.vlt.Shutdown(t.Context())
	reopen(t, e)
	for _, f := range unknown {
		if _, err := os.Stat(filepath.Join(e.dir, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if got := len(dirFiles(t, e.dir)); got != kept+len(unknown) {
		t.Errorf("%d files, want %d", got, kept+len(unknown))
	}
	if n := e.vlt.Status().Notice; !strings.Contains(n, "left alone") {
		t.Errorf("notice %q", n)
	}
	if w := e.get("/api/media/" + photoOne + "/thumb"); w.Code != 200 {
		t.Errorf("the photo is gone: %d", w.Code)
	}
}

// An older database put back next to newer photos must not cost the photos.
func TestOlderDatabaseDoesNotDeleteNewerPhotos(t *testing.T) {
	e := plainEnv(t)
	e.vlt.Shutdown(t.Context())
	older, err := os.ReadFile(filepath.Join(e.dir, "journal.db"))
	if err != nil {
		t.Fatal(err)
	}
	reopen(t, e)
	if w := e.upload(photoOne, "entry_id="+idOne, testJPEG(t, 1)); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	before := len(dirFiles(t, e.dir))
	e.vlt.Shutdown(t.Context())
	if err := os.WriteFile(filepath.Join(e.dir, "journal.db"), older, 0o600); err != nil {
		t.Fatal(err)
	}
	reopen(t, e)
	if got := len(dirFiles(t, e.dir)); got != before || before == 0 {
		t.Errorf("%d photo files left of %d", got, before)
	}
}

// Deleting a photo works off the removal list, which also holds the files of
// uploads that are running at that moment.
func TestDeletingWhileUploadingKeepsTheNewPhotos(t *testing.T) {
	e := plainEnv(t)
	id := func(n int) string { return fmt.Sprintf("01930000-0000-7000-8000-%012d", n) }
	var bodies [][]byte
	for i := range 12 {
		bodies = append(bodies, testJPEG(t, i+1))
	}
	var wg sync.WaitGroup
	for i, b := range bodies {
		wg.Go(func() {
			if w := e.upload(id(i), "entry_id="+idOne, b); w.Code != 201 {
				t.Errorf("upload %d: %d %s", i, w.Code, w.Body)
				return
			}
			if i%2 == 1 {
				e.do(req{method: "DELETE", path: "/api/media/" + id(i)})
			}
		})
	}
	wg.Wait()
	for i := range bodies {
		for _, kind := range []string{"", "/screen", "/thumb"} {
			want := 200
			if i%2 == 1 {
				want = 404
			}
			if w := e.get("/api/media/" + id(i) + kind); w.Code != want {
				t.Errorf("photo %d%s: %d, want %d", i, kind, w.Code, want)
			}
		}
	}
	if got := len(dirFiles(t, e.dir)); got != 3*len(bodies)/2 {
		t.Errorf("%d files on disk", got)
	}
}

func reopen(t *testing.T, e *env) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(e.logs, nil))
	files := media.NewFiles(e.dir)
	v, err := vault.New(t.Context(), e.dir, vault.Options{Logger: log, KDF: fastKDF, CheckEvery: time.Hour, AfterOpen: PhotoCleanup(files, log)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Shutdown(context.Background()) })
	e.vlt = v
	e.srv = New(Options{Port: port, UI: fstest.MapFS{"index.html": {Data: []byte("x")}}, Logger: log, Vault: v, Files: files})
}

// A JPEG whose EXIF says when it was taken, and the offset from UTC at the time.
func jpegTakenAt(t *testing.T, date, offset string) []byte {
	t.Helper()
	le := func(v ...int) (b []byte) {
		for i := 0; i < len(v); i += 2 {
			b = append(b, byte(v[i]), byte(v[i]>>8), byte(v[i]>>16), byte(v[i]>>24))[:len(b)+v[i+1]]
		}
		return
	}
	tiff := []byte("II*\x00\x08\x00\x00\x00")
	tiff = append(tiff, 1, 0)
	tiff = append(tiff, 0x69, 0x87, 4, 0)
	tiff = append(tiff, le(1, 4, 26, 4)...)
	tiff = append(tiff, 0, 0, 0, 0)
	tiff = append(tiff, 2, 0)
	tiff = append(tiff, 0x03, 0x90, 2, 0)
	tiff = append(tiff, le(20, 4, 56, 4)...)
	tiff = append(tiff, 0x11, 0x90, 2, 0)
	tiff = append(tiff, le(7, 4, 76, 4)...)
	tiff = append(tiff, 0, 0, 0, 0)
	tiff = append(tiff, date...)
	tiff = append(tiff, 0)
	tiff = append(tiff, offset...)
	tiff = append(tiff, 0)
	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := append([]byte{0xFF, 0xE1, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}, payload...)
	j := testJPEG(t, 4)
	return append(append(append([]byte{}, j[:2]...), seg...), j[2:]...)
}

func TestTakenDateIsShownAsTheCameraWroteIt(t *testing.T) {
	e := plainEnv(t)
	w := e.upload(photoOne, "entry_id="+idOne, jpegTakenAt(t, "2024:07:14 20:30:05", "+05:30"))
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	p := decode[uploaded](t, w).Photo
	if p.TakenLocal == nil || *p.TakenLocal != "2024-07-14T20:30:05" || p.TakenOffset == nil || *p.TakenOffset != 330 {
		t.Errorf("%+v", p)
	}
	// Stored as a true instant: 15:00:05 UTC.
	var at string
	e.vlt.Status()
	_, st, rel, _ := e.vlt.Acquire(t.Context())
	defer rel()
	m, _ := st.GetMedia(t.Context(), photoOne)
	at = *m.TakenAt
	if at != "2024-07-14T15:00:05.000Z" {
		t.Errorf("stored %s", at)
	}
	// No offset: the wall-clock time is kept as it is.
	w = e.upload(photoTwo, "entry_id="+idOne, jpegTakenAt(t, "2023:01:02 03:04:05", "+0530"))
	p = decode[uploaded](t, w).Photo
	if p.TakenLocal == nil || *p.TakenLocal != "2023-01-02T03:04:05" || p.TakenOffset != nil {
		t.Errorf("no offset: %+v", p)
	}
}

// A client that stops reading a photo must not keep the journal from locking:
// the lock waits for the drain time, then cancels the request, and the stream stops.
func TestLockEndsAStalledPhotoDownload(t *testing.T) {
	e := encEnv(t)
	// Fresh server with a short drain time, over the same journal.
	e.vlt.Shutdown(t.Context())
	files := media.NewFiles(e.dir)
	v, err := vault.New(t.Context(), e.dir, vault.Options{Logger: slog.New(slog.NewTextHandler(e.logs, nil)), KDF: fastKDF, CheckEvery: time.Hour, DrainTimeout: 300 * time.Millisecond, AfterOpen: PhotoCleanup(files, slog.Default())})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.Shutdown(context.Background()) })
	if err := v.Unlock(t.Context(), vault.Credential{Passphrase: []byte(passA)}); err != nil {
		t.Fatal(err)
	}
	e.vlt = v
	e.srv = New(Options{Port: port, UI: fstest.MapFS{"index.html": {Data: []byte("x")}}, Logger: slog.Default(), Vault: v, Files: files})

	// A photo of several megabytes, so that the response cannot fit in the socket buffers.
	img := image.NewRGBA(image.Rect(0, 0, 2400, 1800))
	for i := range img.Pix {
		img.Pix[i] = byte(i*7 + i>>9)
	}
	var b bytes.Buffer
	jpeg.Encode(&b, img, &jpeg.Options{Quality: 95})
	if b.Len() < 3<<20 {
		t.Fatalf("test photo only %d bytes", b.Len())
	}
	if w := e.upload(photoOne, "entry_id="+idOne, b.Bytes()); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}

	ts := httptest.NewServer(e.srv.Handler())
	defer ts.Close()
	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/media/%s HTTP/1.1\r\nHost: %s\r\n\r\n", photoOne, host)
	buf := make([]byte, 100)
	if _, err := io.ReadFull(conn, buf); err != nil { // the response has started; now stop reading
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	if err := v.Lock(t.Context()); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("locking took %v with a stalled download", d)
	}
	// The stream was cut: the rest does not arrive, and a lock leaves no way to ask again.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _ := io.Copy(io.Discard, conn)
	if n >= int64(b.Len()) {
		t.Errorf("the whole photo (%d bytes) was delivered after the lock", n)
	}
	if w := e.get("/api/media/" + photoOne); w.Code != 423 {
		t.Errorf("after lock: %d", w.Code)
	}
}
