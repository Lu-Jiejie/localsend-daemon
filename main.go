// localsend-daemon — a minimal, dependency-free LocalSend (v2.2 protocol) receiver.
//
// Designed to run as a root daemon on Android (Magisk / KernelSU module) so the
// device is reachable 24/7 without the Flutter app being alive: the daemon is an
// orphan process owned by init, so Android's freezer / App Standby / Doze never
// touch it.
//
// In its default "mirror" mode the daemon borrows the official app's identity
// (alias, fingerprint, port, TLS certificate, PIN, quick-save mode, favorites,
// IP filters) from the app's own settings file, and steps aside whenever the app
// is running. Peers therefore see a single device whose behaviour is configured
// entirely from the app.
package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// protocolVersion is the LocalSend protocol version we speak (v2.2).
	protocolVersion = "2.2"
	// multicastGroup is the LocalSend discovery group (IPv4).
	multicastGroup = "224.0.0.167"
	// multicastPort is the fixed LocalSend discovery port.
	multicastPort = 53317
	// defaultAppPackage is the official Android app's package id.
	defaultAppPackage = "org.localsend.localsend_app"
)

// Config is loaded from config.json next to the binary.
type Config struct {
	Alias       string `json:"alias"`
	Port        int    `json:"port"`
	DownloadDir string `json:"download_dir"`
	Pin         string `json:"pin"`
	Fingerprint string `json:"fingerprint"`
	DeviceModel string `json:"device_model"`
	DeviceType  string `json:"device_type"`
	// AnnounceSeconds is how often the device announces itself on the network.
	AnnounceSeconds int `json:"announce_seconds"`

	// MirrorApp adopts the official app's identity and settings.
	MirrorApp  bool   `json:"mirror_app"`
	AppPackage string `json:"app_package"`
	// AppPrefs overrides the settings file location (mainly for testing).
	AppPrefs string `json:"app_prefs"`
	// YieldToApp stands down while the official app is running.
	YieldToApp bool `json:"yield_to_app"`
	// HTTPS mirrors the app's TLS setting; only used when mirroring fails.
	HTTPS bool `json:"https"`
	// NoMulticastListen keeps the daemon from listening for announcements.
	NoMulticastListen bool `json:"no_multicast_listen"`
	// SimulateAppFile stands in for "the app is running" while the file exists,
	// which makes the yield/standby behaviour testable off-device.
	SimulateAppFile string `json:"simulate_app_file"`
	// StateFile is where the runtime snapshot for the module UI is published.
	StateFile string `json:"state_file"`
	// ModuleProp is the module's own module.prop, kept in sync so the manager
	// list shows the current state.
	ModuleProp string `json:"module_prop"`

	// dirFromConfig records whether download_dir was set explicitly; otherwise
	// the app's own destination is mirrored.
	dirFromConfig bool
}

func defaultConfig() Config {
	return Config{
		Alias:           "LocalSend",
		Port:            53317,
		DownloadDir:     defaultDownloadDir(),
		DeviceType:      "mobile",
		AnnounceSeconds: 10,
		MirrorApp:       true,
		AppPackage:      defaultAppPackage,
		YieldToApp:      true,
	}
}

// defaultDownloadDir picks a sane target: on Android the FUSE view of internal
// storage is not always writable by a root daemon, /data/media/0 is the same
// directory without the FUSE indirection.
func defaultDownloadDir() string {
	if st, err := os.Stat("/data/media/0"); err == nil && st.IsDir() {
		return "/data/media/0/Download/LocalSend"
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Downloads", "LocalSend")
	}
	return "downloads"
}

func loadConfig(path string) (Config, error) {
	cfg := defaultConfig()
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return cfg, err
		}
		cfg.Fingerprint = randomHex(16)
		if cfg.DeviceModel == "" {
			cfg.DeviceModel = hostModel()
		}
		if err := saveConfig(path, cfg); err != nil {
			return cfg, err
		}
		return cfg, nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.Fingerprint == "" {
		cfg.Fingerprint = randomHex(16)
		if err := saveConfig(path, cfg); err != nil {
			return cfg, err
		}
	}
	if cfg.DeviceModel == "" {
		cfg.DeviceModel = hostModel()
	}
	if cfg.AnnounceSeconds <= 0 {
		cfg.AnnounceSeconds = 10
	}
	if cfg.AppPackage == "" {
		cfg.AppPackage = defaultAppPackage
	}
	var explicit struct {
		DownloadDir *string `json:"download_dir"`
	}
	if json.Unmarshal(raw, &explicit) == nil && explicit.DownloadDir != nil && *explicit.DownloadDir != "" {
		cfg.dirFromConfig = true
	}
	return cfg, nil
}

func saveConfig(path string, cfg Config) error {
	raw, err := json.MarshalIndent(cfg, "", "    ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}

// hostModel reproduces what the app reports on Android: the device brand run
// through slangs CaseStyle.pascal, i.e. "redmi" -> "Redmi"
// (app/lib/util/native/device_info_helper.dart: deviceModel = deviceInfo.brand
// .toCase(CaseStyle.pascal)). Reporting ro.product.model here instead is what
// made the same device show up as "Redmi" with the app and "23113RKC6C" with
// the daemon.
func hostModel() string {
	if brand := getprop("ro.product.brand"); brand != "" {
		return pascalCase(brand)
	}
	if model := getprop("ro.product.model"); model != "" {
		return model
	}
	if b, err := os.ReadFile("/proc/device-tree/model"); err == nil {
		if s := strings.TrimRight(string(b), "\x00\n"); s != "" {
			return s
		}
	}
	if name, err := os.Hostname(); err == nil {
		return name
	}
	return "Android"
}

// getprop reads an Android system property. The daemon runs as root, so exec is
// available; outside Android (local testing) it simply returns "".
func getprop(name string) string {
	for _, bin := range []string{"getprop", "/system/bin/getprop"} {
		out, err := exec.Command(bin, name).Output()
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(string(out)); v != "" {
			return v
		}
	}
	return ""
}

// pascalCase upper-cases the first rune, matching CaseStyle.pascal for the
// single-word ASCII brands Android reports ("Redmi", "Google", "Samsung").
func pascalCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return hex.EncodeToString([]byte(fmt.Sprintf("%d", time.Now().UnixNano())))
	}
	return hex.EncodeToString(b)
}

// randomUUID returns a RFC 4122 v4 UUID string.
func randomUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return randomHex(16)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// DeviceInfo is the v2.2 "info"/announcement payload (register request and
// multicast announcement share the shape).
type DeviceInfo struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	DeviceModel string `json:"deviceModel,omitempty"`
	DeviceType  string `json:"deviceType,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"`
	Download    bool   `json:"download"`
}

// RegisterResponse is what peers receive from us; it carries no port/protocol.
type RegisterResponse struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	DeviceModel string `json:"deviceModel,omitempty"`
	DeviceType  string `json:"deviceType,omitempty"`
	Fingerprint string `json:"fingerprint"`
	Download    bool   `json:"download"`
}

// App holds the daemon state.
type App struct {
	cfg   Config
	start time.Time
	mux   *http.ServeMux

	mu       sync.Mutex
	cur      *session     // at most one active upload session, like LocalSend
	set      *appSettings // mirrored app settings; nil when unavailable
	self     DeviceInfo   // current identity we advertise
	serving  bool         // HTTP listener is up
	yielding bool         // standing by for the official app
	dir      string       // effective download directory
	watch    *procWatch   // memoised "is the official app running" probe

	// Last mirror report, so a 10s refresh does not repeat the same lines.
	mirrorNote string
	mirrorSig  string

	// Runtime snapshot bookkeeping: skip rewriting an unchanged file to flash.
	stateMu  sync.Mutex
	stateSig string
	stateAt  time.Time
}

func newApp(cfg Config) *App {
	a := &App{cfg: cfg, start: time.Now(), dir: cfg.DownloadDir, watch: newProcWatch(cfg.AppPackage)}
	a.self = DeviceInfo{
		Alias:       cfg.Alias,
		Version:     protocolVersion,
		DeviceModel: cfg.DeviceModel,
		DeviceType:  cfg.DeviceType,
		Fingerprint: cfg.Fingerprint,
		Port:        cfg.Port,
		Protocol:    "http",
		Download:    false,
	}
	if cfg.HTTPS {
		a.self.Protocol = "https"
	}
	return a
}

func main() {
	log.SetFlags(log.LstdFlags)
	exeDir := "."
	if p, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(p)
	}
	cfgPath := flag.String("config", filepath.Join(exeDir, "config.json"), "path to config.json")
	portOverride := flag.Int("port", 0, "override HTTP port")
	dirOverride := flag.String("dir", "", "override download directory")
	prefsOverride := flag.String("app-prefs", "", "override the app settings file")
	noListen := flag.Bool("no-multicast-listen", false, "do not listen for announcements (announce only)")
	noMirror := flag.Bool("no-mirror", false, "do not mirror the official app's identity/settings")
	noYield := flag.Bool("no-yield", false, "keep listening even while the official app runs")
	simulateApp := flag.String("simulate-app-file", "", "treat the app as running while this file exists (testing aid)")
	stateFile := flag.String("state", "", "path to the runtime snapshot read by the module UI (default: beside config.json)")
	flag.Parse()

	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if *portOverride > 0 {
		cfg.Port = *portOverride
	}
	if *dirOverride != "" {
		cfg.DownloadDir = *dirOverride
		cfg.dirFromConfig = true
	}
	if *prefsOverride != "" {
		cfg.AppPrefs = *prefsOverride
	}
	if *noMirror {
		cfg.MirrorApp = false
	}
	if *noYield {
		cfg.YieldToApp = false
	}
	if *noListen {
		cfg.NoMulticastListen = true
	}
	if *simulateApp != "" {
		cfg.SimulateAppFile = *simulateApp
	}
	if cfg.DownloadDir != "" {
		if err := os.MkdirAll(cfg.DownloadDir, 0o755); err != nil {
			log.Printf("warning: cannot create download dir %s: %v", cfg.DownloadDir, err)
		}
	}
	// The module UI reads this snapshot, so it can describe the daemon even when
	// the process is not running.
	if *stateFile != "" {
		cfg.StateFile = *stateFile
	}
	if cfg.StateFile == "" {
		cfg.StateFile = defaultStateFile(*cfgPath)
	}
	if dir := filepath.Dir(cfg.StateFile); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Printf("warning: cannot create state dir %s: %v", dir, err)
		}
	}

	app := newApp(cfg)
	app.refresh()
	app.mux = app.routes()

	log.Printf("localsend-daemon %s: dir=%s mirror=%v yield=%v", protocolVersion, cfg.DownloadDir, cfg.MirrorApp, cfg.YieldToApp)

	go app.announceLoop()
	go app.runNetwork()
	go app.runtimeLoop()

	select {} // run forever; the module supervises the process
}

// routes builds the receiver API.
func (a *App) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/localsend/v2/register", a.handleRegister)
	mux.HandleFunc("/api/localsend/v2/info", a.handleInfo)
	mux.HandleFunc("/api/localsend/v2/prepare-upload", a.handlePrepareUpload)
	mux.HandleFunc("/api/localsend/v2/upload", a.handleUpload)
	mux.HandleFunc("/api/localsend/v2/cancel", a.handleCancel)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		self, set := a.snapshot()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "localsend-daemon (%s)\nalias: %s\nfingerprint: %s\nport: %d\nprotocol: %s\ndownload dir: %s\nuptime: %s\n",
			protocolVersion, self.Alias, self.Fingerprint, self.Port, self.Protocol, a.downloadDir(),
			time.Since(a.start).Round(time.Second))
		if set != nil {
			fmt.Fprintf(w, "settings: %s\nquick save: %s\nreceive pin: %v\nfavorites: %d\n",
				set.Source, set.QuickSave, set.Pin != "", len(set.Favorites))
		} else {
			fmt.Fprint(w, "settings: (own config, app mirroring unavailable)\n")
		}
	})
	return mux
}

// refresh (re)loads the mirrored app settings and recomputes our identity.
// It reports whether the listening parameters changed.
func (a *App) refresh() bool {
	var set *appSettings
	if a.cfg.MirrorApp {
		loaded, err := loadAppSettings(a.cfg.AppPackage, a.cfg.AppPrefs)
		if err != nil {
			// refresh runs every few seconds; say it once, not forever.
			if note := err.Error(); note != a.mirrorNote {
				a.mirrorNote = note
				log.Printf("mirror unavailable: %v", err)
			}
		} else {
			a.mirrorNote = ""
			set = loaded
		}
	}

	next := DeviceInfo{
		Alias:       a.cfg.Alias,
		Version:     protocolVersion,
		DeviceModel: a.cfg.DeviceModel,
		DeviceType:  a.cfg.DeviceType,
		Fingerprint: a.cfg.Fingerprint,
		Port:        a.cfg.Port,
		Protocol:    "http",
	}
	if a.cfg.HTTPS {
		next.Protocol = "https"
	}
	if set != nil {
		next.Alias = set.Alias
		next.Fingerprint = set.Fingerprint
		next.Port = set.Port
		next.Protocol = set.advertiseProtocol()
		if set.DeviceModel != "" {
			next.DeviceModel = set.DeviceModel
		} else {
			// The app has no model override, so it reports the brand; do the same
			// instead of reusing config.json's device_model.
			next.DeviceModel = hostModel()
		}
		if set.DeviceType != "" {
			next.DeviceType = set.DeviceType
		}
		if next.Fingerprint == "" {
			next.Fingerprint = a.cfg.Fingerprint
		}
	}

	dir := a.cfg.DownloadDir
	if set != nil && !a.cfg.dirFromConfig {
		if mirrored := set.receiveDir(); mirrored != "" {
			dir = mirrored
		}
	}
	if dir == "" {
		// Nothing mirrored and nothing configured: land somewhere writable
		// rather than failing every upload.
		dir = defaultDownloadDir()
	}

	a.mu.Lock()
	changed := a.self.Port != next.Port || a.self.Protocol != next.Protocol || a.self.Fingerprint != next.Fingerprint
	dirChanged := a.dir != dir
	a.dir = dir
	a.set = set
	a.self = next
	a.mu.Unlock()

	if dirChanged {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log.Printf("warning: cannot use download dir %s: %v (falling back to %s)", dir, err, defaultDownloadDir())
			a.mu.Lock()
			a.dir = defaultDownloadDir()
			a.mu.Unlock()
			_ = os.MkdirAll(defaultDownloadDir(), 0o755)
		} else {
			log.Printf("download dir: %s", dir)
		}
	}

	if set != nil {
		if sig := set.summary(); sig != a.mirrorSig {
			a.mirrorSig = sig
			log.Print(sig)
		}
	}
	a.writeRuntime()
	return changed
}

// downloadDir is where received files land right now.
func (a *App) downloadDir() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.dir
}

func (a *App) snapshot() (DeviceInfo, *appSettings) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.self, a.set
}

// policy returns the accept rules: mirrored from the app when possible,
// otherwise the daemon's own config.
func (a *App) policy() senderPolicy {
	a.mu.Lock()
	set := a.set
	a.mu.Unlock()
	if set != nil {
		return set.policy()
	}
	return senderPolicy{pin: a.cfg.Pin, quickSave: "on"}
}

func (a *App) isServing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.serving
}

func (a *App) setServing(v bool) {
	a.mu.Lock()
	a.serving = v
	a.mu.Unlock()
	a.writeRuntime()
}

func (a *App) setYielding(v bool) {
	a.mu.Lock()
	changed := a.yielding != v
	a.yielding = v
	a.mu.Unlock()
	if !changed {
		return
	}
	if v {
		log.Printf("official app is running — standing by until it exits")
	} else {
		log.Printf("official app is gone — taking the port back")
	}
	a.writeRuntime()
}

// appRunning reports whether the official app currently holds the device, so we
// must step aside. The pid scan is memoised; a marker file can stand in for it
// during tests.
func (a *App) appRunning() bool {
	if a.cfg.SimulateAppFile != "" {
		if _, err := os.Stat(a.cfg.SimulateAppFile); err == nil {
			return true
		}
	}
	if a.watch == nil {
		a.watch = newProcWatch(a.cfg.AppPackage)
	}
	return a.watch.running()
}

// runNetwork keeps the listener alive: it stands by while the official app runs
// (so the app can bind its port), and takes over again when the app is gone.
func (a *App) runNetwork() {
	for {
		if a.cfg.YieldToApp && a.appRunning() {
			a.setYielding(true)
			// Taking the port back matters far less than giving it up, and the
			// app can stay open for hours — so idle here at 1s, not 500ms.
			time.Sleep(time.Second)
			continue
		}
		a.setYielding(false)

		if a.refresh() && a.isServing() {
			log.Printf("identity changed — restarting the listener")
		}
		self, _ := a.snapshot()

		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", self.Port))
		if err != nil {
			log.Printf("cannot listen on :%d: %v (retrying in 3s)", self.Port, err)
			time.Sleep(3 * time.Second)
			continue
		}
		if strings.EqualFold(self.Protocol, "https") {
			a.mu.Lock()
			set := a.set
			a.mu.Unlock()
			if set == nil {
				log.Printf("protocol is https but app settings are unavailable — cannot serve TLS")
				ln.Close()
				time.Sleep(3 * time.Second)
				continue
			}
			tlsCfg, err := set.tlsConfig()
			if err != nil {
				log.Printf("%v — serving plain HTTP instead", err)
			} else {
				ln = tls.NewListener(ln, tlsCfg)
			}
		}

		udp := a.openMulticast()
		srv := &http.Server{Handler: a.mux, ReadHeaderTimeout: 10 * time.Second}
		a.setServing(true)
		log.Printf("serving on :%d (%s) as %q", self.Port, self.Protocol, self.Alias)
		go a.watchApp(srv, ln, udp)
		if udp != nil {
			go a.readMulticast(udp)
		}

		err = srv.Serve(ln)
		a.setServing(false)
		if udp != nil {
			udp.Close()
		}
		if err != nil && err != http.ErrServerClosed && !isClosedErr(err) {
			log.Printf("server stopped: %v", err)
		}
		time.Sleep(time.Second)
	}
}

// watchApp closes the listeners when the official app appears, and refreshes the
// mirrored settings periodically so edits in the app take effect without a
// restart.
func (a *App) watchApp(srv *http.Server, ln net.Listener, udp *net.UDPConn) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	ticks := 0
	for range ticker.C {
		ticks++
		if a.cfg.YieldToApp && a.appRunning() {
			a.setYielding(true)
			if udp != nil {
				udp.Close()
			}
			srv.Close()
			ln.Close()
			return
		}
		if ticks%33 == 0 { // every ~10s
			a.refresh()
		}
	}
}

func isClosedErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "use of closed network connection")
}

// announceLoop keeps telling the network we exist, but only while we actually
// serve (a peer must never be pointed at a port we do not hold).
func (a *App) announceLoop() {
	interval := time.Duration(a.cfg.AnnounceSeconds) * time.Second
	for {
		if a.isServing() {
			a.announce()
			time.Sleep(interval)
			continue
		}
		time.Sleep(time.Second)
	}
}

// announce sends the multicast announcement out of every usable IPv4 interface.
func (a *App) announce() {
	self, _ := a.snapshot()
	payload, err := json.Marshal(self)
	if err != nil {
		return
	}
	group := &net.UDPAddr{IP: net.ParseIP(multicastGroup), Port: multicastPort}

	ifaces, err := net.Interfaces()
	if err != nil {
		log.Printf("announce: interfaces: %v", err)
		return
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, err := ifi.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipNet.IP.To4()
			if ip4 == nil || ip4.IsLoopback() {
				continue
			}
			conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: ip4}, group)
			if err != nil {
				continue
			}
			_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_, _ = conn.Write(payload)
			_ = conn.Close()
			break // one address per interface is enough
		}
	}
}

// openMulticast tries to listen for announcements. Best effort: the port is
// usually owned by the app or the OS may filter multicast for us.
func (a *App) openMulticast() *net.UDPConn {
	if a.cfg.NoMulticastListen {
		return nil
	}
	group := &net.UDPAddr{IP: net.ParseIP(multicastGroup), Port: multicastPort}
	conn, err := net.ListenMulticastUDP("udp4", nil, group)
	if err != nil {
		log.Printf("multicast receive unavailable (%v) — announce-only mode", err)
		return nil
	}
	_ = conn.SetReadBuffer(1 << 20)
	return conn
}

// readMulticast hears announcements of other devices and registers with them, so
// a fresh PC shows up in our logs immediately and we appear in its list.
func (a *App) readMulticast(conn *net.UDPConn) {
	self, _ := a.snapshot()
	buf := make([]byte, 64*1024)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			return // listener closed
		}
		var info DeviceInfo
		if err := json.Unmarshal(buf[:n], &info); err != nil {
			continue
		}
		if info.Fingerprint == self.Fingerprint || info.Alias == "" {
			continue // our own announcement bouncing back
		}
		log.Printf("heard announcement: %q at %s (%s:%d)", info.Alias, src.IP, info.Protocol, info.Port)
		go a.registerWith(src.IP.String(), info.Port)
	}
}

// registerWith answers an announcement with a register request, which is what
// makes this device appear in the peer's list.
func (a *App) registerWith(host string, port int) {
	if port <= 0 {
		port = 53317
	}
	self, _ := a.snapshot()
	body, err := json.Marshal(self)
	if err != nil {
		return
	}
	// We answer in plaintext: it is our only way to reach a peer we just heard.
	url := fmt.Sprintf("http://%s:%d/api/localsend/v2/register", host, port)
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Post(url, "application/json", strings.NewReader(string(body)))
	if err != nil {
		log.Printf("register with %s:%d failed: %v", host, port, err)
		return
	}
	defer resp.Body.Close()
	var peer RegisterResponse
	if err := json.NewDecoder(resp.Body).Decode(&peer); err == nil && peer.Alias != "" {
		log.Printf("registered with %q at %s:%d (http %d)", peer.Alias, host, port, resp.StatusCode)
	}
}
