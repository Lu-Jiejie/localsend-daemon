package main

// Mirror mode: inherit the official LocalSend app's identity and settings so the
// daemon is *the same device* the app represents — one entry in the peer's list,
// configured entirely from the app's own settings screen.
//
// Everything below reads the app's Flutter shared_preferences store, which on
// Android lives in shared_prefs/FlutterSharedPreferences.xml with a "flutter."
// prefix on every key.

import (
	"crypto/tls"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// appPrefsCandidates lists where the app's settings file may live.
func appPrefsCandidates(pkg string) []string {
	return []string{
		fmt.Sprintf("/data/data/%s/shared_prefs/FlutterSharedPreferences.xml", pkg),
		fmt.Sprintf("/data/user/0/%s/shared_prefs/FlutterSharedPreferences.xml", pkg),
		fmt.Sprintf("/data/data/%s/files/app_flutter/FlutterSharedPreferences.xml", pkg),
	}
}

// --- XML model ---------------------------------------------------------------

type prefsDoc struct {
	XMLName xml.Name     `xml:"map"`
	Strings []prefString `xml:"string"`
	Ints    []prefScalar `xml:"int"`
	Longs   []prefScalar `xml:"long"`
	Bools   []prefScalar `xml:"boolean"`
	Sets    []prefStrSet `xml:"set"`
	Floats  []prefScalar `xml:"float"`
}

type prefString struct {
	Name  string `xml:"name,attr"`
	Value string `xml:",chardata"`
}

type prefScalar struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

type prefStrSet struct {
	Name    string       `xml:"name,attr"`
	Strings []prefString `xml:"string"`
}

// securityContext is the JSON blob stored by the app under ls_security_context.
type securityContext struct {
	PrivateKey      string `json:"privateKey"`
	PublicKey       string `json:"publicKey"`
	Certificate     string `json:"certificate"`
	CertificateHash string `json:"certificateHash"`
}

// appSettings is the subset of the app's configuration the daemon honours.
type appSettings struct {
	Alias       string
	DeviceModel string
	DeviceType  string
	Port        int
	HTTPS       bool
	Fingerprint string // == certificateHash, the app's device identity
	CertPEM     string
	KeyPEM      string
	Pin         string
	QuickSave   string          // off | on | paired
	Favorites   map[string]bool // fingerprints auto-accepted in "paired" mode
	Whitelist   []string
	Blacklist   []string
	Destination string // ls_destination, as the app stores it
	Source      string // file the settings were read from
}

// loadAppSettings reads and parses the app's settings file.
func loadAppSettings(pkg, override string) (*appSettings, error) {
	var candidates []string
	if override != "" {
		candidates = []string{override}
	} else {
		candidates = appPrefsCandidates(pkg)
	}

	var lastErr error
	for _, path := range candidates {
		raw, err := os.ReadFile(path)
		if err != nil {
			lastErr = err
			continue
		}
		s, err := parseAppSettings(raw)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", path, err)
			continue
		}
		s.Source = path
		return s, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no settings file found for %s", pkg)
	}
	return nil, lastErr
}

func parseAppSettings(raw []byte) (*appSettings, error) {
	var doc prefsDoc
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}

	strs := make(map[string]string, len(doc.Strings))
	for _, s := range doc.Strings {
		strs[strings.TrimPrefix(s.Name, "flutter.")] = s.Value
	}
	nums := make(map[string]string, len(doc.Ints)+len(doc.Longs))
	for _, v := range doc.Ints {
		nums[strings.TrimPrefix(v.Name, "flutter.")] = v.Value
	}
	for _, v := range doc.Longs {
		nums[strings.TrimPrefix(v.Name, "flutter.")] = v.Value
	}
	bools := make(map[string]bool, len(doc.Bools))
	for _, v := range doc.Bools {
		bools[strings.TrimPrefix(v.Name, "flutter.")] = v.Value == "true"
	}
	sets := make(map[string][]string, len(doc.Sets))
	for _, s := range doc.Sets {
		key := strings.TrimPrefix(s.Name, "flutter.")
		values := make([]string, 0, len(s.Strings))
		for _, item := range s.Strings {
			values = append(values, item.Value)
		}
		sets[key] = values
	}

	s := &appSettings{
		Alias:       strs["ls_alias"],
		DeviceModel: strs["ls_device_model"],
		DeviceType:  strs["ls_device_type"],
		Port:        53317,
		HTTPS:       true,
		Pin:         strs["ls_receive_pin"],
		QuickSave:   strs["ls_quick_save"],
		Favorites:   map[string]bool{},
		Whitelist:   sets["ls_network_whitelist"],
		Blacklist:   sets["ls_network_blacklist"],
		Destination: strs["ls_destination"],
	}
	if s.Alias == "" {
		return nil, fmt.Errorf("no ls_alias in settings")
	}
	if p, err := strconv.Atoi(nums["ls_port"]); err == nil && p > 0 {
		s.Port = p
	}
	if v, ok := bools["ls_https"]; ok {
		s.HTTPS = v
	}
	if s.QuickSave == "" {
		s.QuickSave = "paired" // the app's own default
	}

	if rawCtx := strs["ls_security_context"]; rawCtx != "" {
		var ctx securityContext
		if err := json.Unmarshal([]byte(rawCtx), &ctx); err == nil {
			s.Fingerprint = ctx.CertificateHash
			s.CertPEM = ctx.Certificate
			s.KeyPEM = ctx.PrivateKey
		}
	}

	for _, entry := range sets["ls_favorites"] {
		var fav struct {
			Fingerprint string `json:"fingerprint"`
		}
		if err := json.Unmarshal([]byte(entry), &fav); err == nil && fav.Fingerprint != "" {
			s.Favorites[strings.ToUpper(fav.Fingerprint)] = true
		}
	}
	return s, nil
}

// tlsConfig builds a server config from the app's own certificate, so peers see
// exactly the certificate they already know (same fingerprint, no re-trust).
func (s *appSettings) tlsConfig() (*tls.Config, error) {
	if s.CertPEM == "" || s.KeyPEM == "" {
		return nil, fmt.Errorf("app settings carry no certificate")
	}
	cert, err := tls.X509KeyPair([]byte(s.CertPEM), []byte(s.KeyPEM))
	if err != nil {
		return nil, fmt.Errorf("app certificate unusable: %w", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		// Ask for (but do not require) a client certificate: the app's own peers
		// always present one, and declining to verify keeps us compatible with
		// every client.
		ClientAuth: tls.RequestClientCert,
		MinVersion: tls.VersionTLS12,
	}, nil
}

// --- sender policy -----------------------------------------------------------

// senderPolicy decides whether a sender may upload. It mirrors the app's
// settings: black/whitelist, receive PIN, and quick-save mode (off / on /
// paired-with-favorites).
type senderPolicy struct {
	pin       string
	quickSave string
	favorites map[string]bool
	whitelist []string
	blacklist []string
}

func (s *appSettings) policy() senderPolicy {
	return senderPolicy{
		pin:       s.Pin,
		quickSave: s.QuickSave,
		favorites: s.Favorites,
		whitelist: s.Whitelist,
		blacklist: s.Blacklist,
	}
}

// check returns the HTTP status to answer with and a human-readable reason.
// Status 0 means "accepted".
func (p senderPolicy) check(ip, fingerprint, pin string) (int, string) {
	if matchAny(p.blacklist, ip) {
		return 403, "blocked by the blacklist in the app settings"
	}
	if len(p.whitelist) > 0 && !matchAny(p.whitelist, ip) {
		return 403, "sender is not in the whitelist from the app settings"
	}
	if p.pin != "" && pin != p.pin {
		return 401, "wrong or missing PIN (set in the app)"
	}
	switch p.quickSave {
	case "on":
		return 0, ""
	case "paired":
		if p.favorites[strings.ToUpper(fingerprint)] {
			return 0, ""
		}
		return 403, "quick save is 'paired' and this sender is not a favorite in the app"
	default: // off
		if p.pin != "" {
			return 0, "" // a matching PIN stands in for the manual confirmation
		}
		return 403, "quick save is off in the app; enable it or set a receive PIN to allow unattended receives"
	}
}

// matchAny reports whether ip matches any entry: exact IP, CIDR, or a
// trailing-* prefix such as 192.168.0.*
func matchAny(entries []string, ip string) bool {
	parsed := net.ParseIP(ip)
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, network, err := net.ParseCIDR(entry); err == nil && parsed != nil && network.Contains(parsed) {
				return true
			}
			continue
		}
		if strings.HasSuffix(entry, "*") {
			if strings.HasPrefix(ip, strings.TrimSuffix(entry, "*")) {
				return true
			}
			continue
		}
		if entry == ip {
			return true
		}
	}
	return false
}

// --- process detection -------------------------------------------------------

// procWatch answers "is the official app running?" for the yield loop. A
// process cannot change its cmdline, so each pid is inspected once and
// remembered; entries expire so a recycled pid is looked at again. This keeps
// the per-tick cost at one directory read instead of one file read per process.
//
// The yield loop and the runtime snapshot both ask, from different goroutines,
// so the bookkeeping is behind a mutex.
type procWatch struct {
	mu      sync.Mutex
	pkg     string
	memo    map[string]procEntry
	matched string
	seq     int
}

type procEntry struct {
	hit bool
	at  int64 // unix seconds
}

func newProcWatch(pkg string) *procWatch {
	return &procWatch{pkg: pkg, memo: make(map[string]procEntry, 256)}
}

func (w *procWatch) running() bool { return w.pid() != "" }

// pid returns the app's pid, or "" when it is not running.
func (w *procWatch) pid() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.matched != "" {
		if _, err := os.Stat("/proc/" + w.matched); err == nil {
			return w.matched
		}
		delete(w.memo, w.matched)
		w.matched = ""
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return ""
	}
	now := time.Now().Unix()
	if len(w.memo) > 8192 {
		w.memo = make(map[string]procEntry, 256)
	}
	for _, e := range entries {
		name := e.Name()
		if name[0] < '0' || name[0] > '9' {
			continue
		}
		ent, ok := w.memo[name]
		if !ok || now-ent.at > entryTTL(name) {
			ent = procEntry{hit: cmdlineHas(filepath.Join("/proc", name, "cmdline"), w.pkg), at: now}
			w.memo[name] = ent
		}
		if ent.hit {
			w.matched = name
			return name
		}
	}
	return ""
}

// entryTTL staggers re-inspection across pids so no single tick re-reads them
// all at once.
func entryTTL(pid string) int64 {
	var h int64
	for i := 0; i < len(pid); i++ {
		h = h*31 + int64(pid[i])
	}
	if h < 0 {
		h = -h
	}
	return 40 + h%21
}

func cmdlineHas(path, needle string) bool {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return false
	}
	return strings.Contains(strings.ReplaceAll(string(raw), "\x00", " "), needle)
}

// receiveDir translates the app's "save to folder" setting into a path this
// root daemon can actually write. Android hands apps a FUSE view
// (/storage/emulated/0) that root does not get to write through, so the same
// directory is addressed directly under /data/media.
func (s *appSettings) receiveDir() string {
	dest := strings.TrimSpace(s.Destination)
	if dest == "" {
		return ""
	}
	if strings.HasPrefix(dest, "content://") {
		if mapped := safPath(dest); mapped != "" {
			return strings.TrimRight(mapped, "/")
		}
		return ""
	}
	mapped := dest
	switch {
	case strings.HasPrefix(dest, "/storage/emulated/"):
		mapped = "/data/media/" + strings.TrimPrefix(dest, "/storage/emulated/")
	case strings.HasPrefix(dest, "/storage/self/primary"):
		mapped = "/data/media/0" + strings.TrimPrefix(dest, "/storage/self/primary")
	case strings.HasPrefix(dest, "/sdcard"):
		mapped = "/data/media/0" + strings.TrimPrefix(dest, "/sdcard")
	}
	return strings.TrimRight(mapped, "/")
}

// safPath turns a Storage Access Framework tree URI into the directory behind
// it, e.g. content://com.android.externalstorage.documents/tree/primary:Download/LocalSend
// becomes /data/media/0/Download/LocalSend. Unknown providers yield "".
func safPath(uri string) string {
	const external = "content://com.android.externalstorage.documents/"
	rest := strings.TrimPrefix(uri, external)
	if rest == uri {
		return ""
	}
	// Tree URIs may carry a tree/ or document/ tail; only the doc id matters.
	rest = strings.TrimPrefix(rest, "tree/")
	rest = strings.TrimPrefix(rest, "document/")
	if i := strings.Index(rest, "/document/"); i >= 0 {
		rest = rest[:i]
	}
	if decoded, err := url.PathUnescape(rest); err == nil {
		rest = decoded
	}
	volume, rel, ok := strings.Cut(rest, ":")
	if !ok || volume == "" {
		return ""
	}
	if volume == "primary" {
		volume = "0"
	}
	base := "/data/media/" + volume
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return base
	}
	return base + "/" + rel
}

// advertiseProtocol is what we put in announcements.
func (s *appSettings) advertiseProtocol() string {
	if s.HTTPS {
		return "https"
	}
	return "http"
}

// summary is the one-line report of what was mirrored, also used to detect
// changes so the same line is not logged every refresh.
func (s *appSettings) summary() string {
	return fmt.Sprintf("mirroring app settings from %s: alias=%q fingerprint=%s port=%d tls=%v pin=%v quickSave=%s favorites=%d whitelist=%d blacklist=%d dir=%q",
		s.Source, s.Alias, shortFingerprint(s.Fingerprint), s.Port, s.HTTPS,
		s.Pin != "", s.QuickSave, len(s.Favorites), len(s.Whitelist), len(s.Blacklist), s.receiveDir())
}

func shortFingerprint(fp string) string {
	if len(fp) <= 12 {
		return fp
	}
	return fp[:12] + "…"
}
