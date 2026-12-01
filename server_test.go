package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newTestApp builds an App that writes into a throwaway directory and accepts
// every sender (quick-save on, no PIN).
func newTestApp(t *testing.T, dir string) *App {
	t.Helper()
	cfg := defaultConfig()
	cfg.DownloadDir = dir
	a := newApp(cfg)
	a.set = &appSettings{QuickSave: "on"}
	a.mux = a.routes()
	return a
}

func prepareUpload(t *testing.T, a *App, files map[string]FileDTO) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"info":{"alias":"sender","fingerprint":"AA"},"files":` + filesJSON(files) + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/localsend/v2/prepare-upload", strings.NewReader(body))
	req.RemoteAddr = "192.168.0.50:12345"
	rec := httptest.NewRecorder()
	a.mux.ServeHTTP(rec, req)
	return rec
}

func filesJSON(files map[string]FileDTO) string {
	var sb strings.Builder
	sb.WriteString("{")
	first := true
	for id, f := range files {
		if !first {
			sb.WriteString(",")
		}
		first = false
		sb.WriteString(`"` + id + `":{"id":"` + id + `","fileName":"` + f.FileName +
			`","size":` + itoa(f.Size) + `,"fileType":"application/octet-stream"}`)
	}
	sb.WriteString("}")
	return sb.String()
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// A sender that dies mid-transfer must not block the next one forever: the
// session expires after a period of silence.
func TestStaleSessionExpires(t *testing.T) {
	a := newTestApp(t, t.TempDir())
	files := map[string]FileDTO{"1": {ID: "1", FileName: "a.txt", Size: 3}}

	if rec := prepareUpload(t, a, files); rec.Code != http.StatusOK {
		t.Fatalf("first prepare-upload = %d, want 200", rec.Code)
	}
	if rec := prepareUpload(t, a, files); rec.Code != http.StatusConflict {
		t.Fatalf("second prepare-upload = %d, want 409 while a session is open", rec.Code)
	}

	a.mu.Lock()
	a.cur.lastSeen = time.Now().Add(-sessionIdleTTL - time.Second)
	a.mu.Unlock()

	if rec := prepareUpload(t, a, files); rec.Code != http.StatusOK {
		t.Fatalf("prepare-upload after the session went stale = %d, want 200", rec.Code)
	}
}

// A live session must survive: expiry is idle-based, not age-based.
func TestActiveSessionIsKept(t *testing.T) {
	a := newTestApp(t, t.TempDir())
	files := map[string]FileDTO{"1": {ID: "1", FileName: "a.txt", Size: 3}}
	if rec := prepareUpload(t, a, files); rec.Code != http.StatusOK {
		t.Fatalf("prepare-upload = %d, want 200", rec.Code)
	}
	a.mu.Lock()
	a.cur.lastSeen = time.Now().Add(-sessionIdleTTL / 2)
	a.mu.Unlock()
	if rec := prepareUpload(t, a, files); rec.Code != http.StatusConflict {
		t.Fatalf("prepare-upload = %d, want 409 for a session that is still alive", rec.Code)
	}
}

// A stranger on the LAN must not be able to cancel a transfer.
func TestCancelRequiresMatchingPeer(t *testing.T) {
	a := newTestApp(t, t.TempDir())
	files := map[string]FileDTO{"1": {ID: "1", FileName: "a.txt", Size: 3}}
	if rec := prepareUpload(t, a, files); rec.Code != http.StatusOK {
		t.Fatalf("prepare-upload = %d, want 200", rec.Code)
	}
	a.mu.Lock()
	id := a.cur.id
	a.mu.Unlock()

	stranger := httptest.NewRequest(http.MethodPost, "/api/localsend/v2/cancel?sessionId="+id, nil)
	stranger.RemoteAddr = "10.9.9.9:5000"
	a.mux.ServeHTTP(httptest.NewRecorder(), stranger)
	a.mu.Lock()
	alive := a.cur != nil
	a.mu.Unlock()
	if !alive {
		t.Fatal("a stranger cancelled the session")
	}

	owner := httptest.NewRequest(http.MethodPost, "/api/localsend/v2/cancel?sessionId="+id, nil)
	owner.RemoteAddr = "192.168.0.50:12345"
	a.mux.ServeHTTP(httptest.NewRecorder(), owner)
	a.mu.Lock()
	alive = a.cur != nil
	a.mu.Unlock()
	if alive {
		t.Fatal("the sender could not cancel its own session")
	}
}

// A body longer than the declared size must fail and leave nothing behind.
func TestOversizedUploadLeavesNoFile(t *testing.T) {
	dir := t.TempDir()
	a := newTestApp(t, dir)

	files := map[string]FileDTO{"1": {ID: "1", FileName: "big.txt", Size: 4}}
	rec := prepareUpload(t, a, files)
	if rec.Code != http.StatusOK {
		t.Fatalf("prepare-upload = %d, want 200", rec.Code)
	}
	var resp PrepareUploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	token := resp.Files["1"]

	// Ten bytes offered for a file declared as four.
	up := httptest.NewRequest(http.MethodPost,
		"/api/localsend/v2/upload?sessionId="+resp.SessionID+"&fileId=1&token="+token,
		strings.NewReader("0123456789"))
	up.RemoteAddr = "192.168.0.50:12345"
	upRec := httptest.NewRecorder()
	a.mux.ServeHTTP(upRec, up)
	if upRec.Code == http.StatusOK {
		t.Fatalf("oversized upload = %d, want an error", upRec.Code)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		t.Errorf("partial file left behind: %s", e.Name())
	}
}

// A complete upload lands on disk, and a second file with the same name gets a
// distinct name instead of overwriting the first one.
func TestUploadKeepsBothFiles(t *testing.T) {
	dir := t.TempDir()
	a := newTestApp(t, dir)

	for i := 0; i < 2; i++ {
		files := map[string]FileDTO{"1": {ID: "1", FileName: "note.txt", Size: 5}}
		rec := prepareUpload(t, a, files)
		if rec.Code != http.StatusOK {
			t.Fatalf("prepare-upload #%d = %d", i, rec.Code)
		}
		var resp PrepareUploadResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		up := httptest.NewRequest(http.MethodPost,
			"/api/localsend/v2/upload?sessionId="+resp.SessionID+"&fileId=1&token="+resp.Files["1"],
			strings.NewReader("hello"))
		up.RemoteAddr = "192.168.0.50:12345"
		upRec := httptest.NewRecorder()
		a.mux.ServeHTTP(upRec, up)
		if upRec.Code != http.StatusOK {
			t.Fatalf("upload #%d = %d, want 200", i, upRec.Code)
		}
	}

	for _, name := range []string{"note.txt", "note (1).txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
}

// createUnique must never hand the same path out twice.
func TestCreateUniqueIsExclusive(t *testing.T) {
	dir := t.TempDir()
	first, p1, err := createUnique(filepath.Join(dir, "x.bin"))
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	defer first.Close()
	second, p2, err := createUnique(filepath.Join(dir, "x.bin"))
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	defer second.Close()
	if p1 == p2 {
		t.Fatalf("both handles got %q", p1)
	}
	if filepath.Base(p2) != "x (1).bin" {
		t.Fatalf("second name = %q, want x (1).bin", filepath.Base(p2))
	}
}
