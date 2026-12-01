package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FileDTO is one entry of the sender's file map (v2.2).
type FileDTO struct {
	ID       string          `json:"id"`
	FileName string          `json:"fileName"`
	Size     int64           `json:"size"`
	FileType string          `json:"fileType"`
	Sha256   string          `json:"sha256,omitempty"`
	Preview  string          `json:"preview,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// PrepareUploadRequest is the body of POST /api/localsend/v2/prepare-upload.
type PrepareUploadRequest struct {
	Info  DeviceInfo         `json:"info"`
	Files map[string]FileDTO `json:"files"`
}

// PrepareUploadResponse is what we answer with.
type PrepareUploadResponse struct {
	SessionID string            `json:"sessionId"`
	Files     map[string]string `json:"files"`
}

type fileStatus int

const (
	statusPending fileStatus = iota
	statusInProgress
	statusDone
	statusFailed
)

type sessionFile struct {
	dto    FileDTO
	token  string
	status fileStatus
}

type session struct {
	id       string
	senderIP string
	alias    string
	files    map[string]*sessionFile
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeEmpty(w http.ResponseWriter, status int) {
	w.WriteHeader(status)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"message": msg})
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// handleRegister answers POST /api/localsend/v2/register. Peers send their own
// device info; we only need to answer with ours so they can store us.
func (a *App) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var info DeviceInfo
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&info)
	if info.Alias != "" {
		log.Printf("register from %q (%s)", info.Alias, remoteIP(r))
	}
	self, _ := a.snapshot()
	writeJSON(w, http.StatusOK, RegisterResponse{
		Alias:       self.Alias,
		Version:     self.Version,
		DeviceModel: self.DeviceModel,
		DeviceType:  self.DeviceType,
		Fingerprint: self.Fingerprint,
		Download:    self.Download,
	})
}

// handleInfo answers GET /api/localsend/v2/info.
func (a *App) handleInfo(w http.ResponseWriter, r *http.Request) {
	self, _ := a.snapshot()
	writeJSON(w, http.StatusOK, RegisterResponse{
		Alias:       self.Alias,
		Version:     self.Version,
		DeviceModel: self.DeviceModel,
		DeviceType:  self.DeviceType,
		Fingerprint: self.Fingerprint,
		Download:    self.Download,
	})
}

// handlePrepareUpload accepts every offered file and hands out one token per file.
func (a *App) handlePrepareUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	query := r.URL.Query()

	var req PrepareUploadRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid body")
		return
	}
	if len(req.Files) == 0 {
		writeError(w, http.StatusBadRequest, "No files provided")
		return
	}

	// Apply the rules configured in the official app (black/whitelist, receive
	// PIN, quick-save mode with favorites).
	if status, reason := a.policy().check(remoteIP(r), req.Info.Fingerprint, query.Get("pin")); status != 0 {
		log.Printf("prepare-upload from %q (%s) rejected (%d): %s", req.Info.Alias, remoteIP(r), status, reason)
		writeError(w, status, reason)
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cur != nil {
		writeError(w, http.StatusConflict, "Blocked by another session")
		return
	}

	sess := &session{
		id:       randomUUID(),
		senderIP: remoteIP(r),
		alias:    req.Info.Alias,
		files:    make(map[string]*sessionFile, len(req.Files)),
	}
	tokens := make(map[string]string, len(req.Files))
	for id, dto := range req.Files {
		token := randomUUID()
		sess.files[id] = &sessionFile{dto: dto, token: token, status: statusPending}
		tokens[id] = token
	}
	a.cur = sess

	var total int64
	for _, f := range req.Files {
		total += f.Size
	}
	log.Printf("session %s: %d file(s), %s from %q (%s)", sess.id, len(req.Files), humanBytes(total), sess.alias, sess.senderIP)

	writeJSON(w, http.StatusOK, PrepareUploadResponse{SessionID: sess.id, Files: tokens})
}

// handleUpload streams a single file body to disk.
func (a *App) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	query := r.URL.Query()
	sessionID := query.Get("sessionId")
	fileID := query.Get("fileId")
	token := query.Get("token")
	if sessionID == "" || fileID == "" || token == "" {
		writeError(w, http.StatusBadRequest, "Missing parameters")
		return
	}

	ip := remoteIP(r)

	a.mu.Lock()
	sess := a.cur
	if sess == nil || sess.id != sessionID || sess.senderIP != ip {
		a.mu.Unlock()
		writeError(w, http.StatusForbidden, "Invalid token or IP address")
		return
	}
	file, ok := sess.files[fileID]
	if !ok || file.token != token {
		a.mu.Unlock()
		writeError(w, http.StatusForbidden, "Invalid token or IP address")
		return
	}
	if file.status == statusInProgress {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, "File already in progress")
		return
	}
	if file.status == statusDone {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, "File already received")
		return
	}
	file.status = statusInProgress
	dto := file.dto
	a.mu.Unlock()

	path, err := a.writeFile(r.Body, dto)
	status := statusDone
	if err != nil {
		status = statusFailed
		log.Printf("upload failed for %q: %v", dto.FileName, err)
	}

	allDone := false
	a.mu.Lock()
	if cur := a.cur; cur != nil && cur.id == sessionID {
		if f, ok := cur.files[fileID]; ok {
			f.status = status
		}
		allDone = true
		for _, f := range cur.files {
			if f.status == statusPending || f.status == statusInProgress {
				allDone = false
				break
			}
		}
		if allDone {
			a.cur = nil
		}
	}
	a.mu.Unlock()

	if err != nil {
		writeError(w, http.StatusInternalServerError, "Could not save file")
		return
	}
	log.Printf("saved %q -> %s", dto.FileName, path)
	writeEmpty(w, http.StatusOK)
	if allDone {
		log.Printf("session %s finished", sessionID)
	}
}

// handleCancel drops the session.
func (a *App) handleCancel(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("sessionId")
	a.mu.Lock()
	if a.cur != nil && (sessionID == "" || a.cur.id == sessionID) {
		log.Printf("session %s cancelled by sender", a.cur.id)
		a.cur = nil
	}
	a.mu.Unlock()
	writeEmpty(w, http.StatusOK)
}

// writeFile copies the request body to the download directory and returns the
// path written.
func (a *App) writeFile(body io.Reader, dto FileDTO) (string, error) {
	rel, err := safeRelPath(dto.FileName)
	if err != nil {
		return "", err
	}
	target := filepath.Join(a.cfg.DownloadDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	target = uniquePath(target)

	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		// Android's FUSE layer can reject writes to some locations; fall back to
		// the app-private directory rather than dropping the transfer.
		fallback := filepath.Join("/data/local/tmp/localsend-recv", filepath.FromSlash(rel))
		if err2 := os.MkdirAll(filepath.Dir(fallback), 0o755); err2 != nil {
			return "", err
		}
		f, err = os.OpenFile(uniquePath(fallback), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return "", err
		}
		target = f.Name()
	}
	defer f.Close()

	n, err := io.Copy(f, body)
	if err != nil {
		return target, err
	}
	if dto.Size > 0 && n != dto.Size {
		return target, fmt.Errorf("size mismatch: got %d, expected %d", n, dto.Size)
	}
	if err := f.Sync(); err != nil {
		return target, err
	}
	return target, nil
}

// safeRelPath turns a sender-supplied name (folders arrive as "dir/file.txt")
// into a relative path that cannot escape the download directory.
func safeRelPath(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	name = strings.ReplaceAll(name, "\x00", "")
	parts := strings.Split(name, "/")
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." {
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		return "", fmt.Errorf("invalid file name %q", name)
	}
	return strings.Join(kept, "/"), nil
}

// uniquePath returns path, or "name (1).ext" style if it already exists.
func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; i < 1000; i++ {
		candidate := filepath.Join(dir, stem+" ("+strconv.Itoa(i)+")"+ext)
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	return filepath.Join(dir, stem+" ("+strconv.Itoa(len(base))+")"+ext)
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
