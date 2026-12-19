package main

import (
	_ "embed"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// One-liner installers, personalized per request: the server bakes its own URL,
// the token, and the query-string identity into the script, so joining a
// machine is a single copy-paste. The binaries themselves are served from
// BIN_DIR (bundled into the docker image by `make release` during the build).
//
//go:embed install/install.sh
var installSh string

//go:embed install/install.ps1
var installPs1 string

// Params are embedded into a shell script, so keep them to a safe alphabet.
var (
	installParamRe = regexp.MustCompile(`^[A-Za-z0-9._,-]*$`)
	// A git remote needs @ : / for scp-style and URL forms. Still no quotes,
	// spaces, backticks or $ — it is pasted into a shell script.
	gitRemoteRe = regexp.MustCompile(`^[A-Za-z0-9._:/@+-]*$`)
	binNameRe   = regexp.MustCompile(`^hivemind-(darwin|linux|windows)-(amd64|arm64)(\.exe)?$`)

	installHostRe = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?|\[[0-9A-Fa-f:.]{2,45}\])(:[0-9]{1,5})?$`)
)

func shSingleQuoted(s string) string {
	return strings.ReplaceAll(s, `'`, `'\''`)
}

func psSingleQuoted(s string) string {
	return psQuotes.Replace(s)
}

var psQuotes = strings.NewReplacer(
	"'", "''",
	"\u2018", "\u2018\u2018",
	"\u2019", "\u2019\u2019",
	"\u201a", "\u201a\u201a",
	"\u201b", "\u201b\u201b",
)

// handleInstallScript serves /install.sh and /install.ps1. Auth is the token
// as a query parameter — the script is fetched by curl|sh where a header
// can't reach the piped script, and the token has to be embedded in it anyway.
func (app *App) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	switch app.checkToken(r, r.URL.Query().Get("token")) {
	case authBearer:
	case authThrottled:
		app.writeThrottled(w, r)
		return
	default:
		http.Error(w, "missing or invalid ?token=", http.StatusUnauthorized)
		return
	}
	if !installHostRe.MatchString(r.Host) {
		http.Error(w, "invalid Host header", http.StatusBadRequest)
		return
	}
	if strings.ContainsAny(app.cfg.Token, "\r\n\x00") {
		http.Error(w, "server's HIVEMIND_TOKEN has characters that cannot be embedded safely",
			http.StatusInternalServerError)
		return
	}
	q := r.URL.Query()
	name, account, tags, accept := q.Get("name"), q.Get("account"), q.Get("tags"), q.Get("accept")
	uninstall, upgrade := q.Get("uninstall"), q.Get("upgrade")
	modules := q.Get("modules")
	if modules != "" {
		for _, m := range strings.Split(modules, ",") {
			if !moduleNameRe.MatchString(m) {
				http.Error(w, "invalid module name in ?modules=", http.StatusBadRequest)
				return
			}
		}
	}
	for _, v := range []string{name, account, tags, accept, uninstall, upgrade} {
		if !installParamRe.MatchString(v) {
			http.Error(w, "invalid characters in query parameter", http.StatusBadRequest)
			return
		}
	}

	if !gitRemoteRe.MatchString(app.cfg.DotfilesRepo) {
		http.Error(w, "server's DOTFILES_REPO has characters that cannot be embedded safely",
			http.StatusInternalServerError)
		return
	}

	tpl, token := installSh, shSingleQuoted(app.cfg.Token)
	if strings.HasSuffix(r.URL.Path, ".ps1") {
		tpl, token = installPs1, psSingleQuoted(app.cfg.Token)
	}
	scheme := "http"
	if app.secureRequest(r) {
		scheme = "https"
	}
	repl := strings.NewReplacer(
		"__URL__", scheme+"://"+r.Host,
		"__TOKEN__", token, // the query token matched it; embed the canonical value
		"__NAME__", name,
		"__ACCOUNT__", account,
		"__TAGS__", tags,
		"__ACCEPT__", accept,
		"__MODULES__", modules,
		"__UNINSTALL__", uninstall,
		"__UPGRADE__", upgrade,
		"__DOTFILES_REPO__", app.cfg.DotfilesRepo,
	)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(repl.Replace(tpl)))
}

// binSum memoizes one binary's sha256 against the file identity it was taken
// from, so a rebuilt BIN_DIR invalidates itself.
type binSum struct {
	sum   string
	size  int64
	mtime int64
}

// binaryName is the BIN_DIR file for one platform, or "" if the pair is not a
// platform we cross-compile for.
func binaryName(goos, goarch string) string {
	name := "hivemind-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	if !binNameRe.MatchString(name) {
		return ""
	}
	return name
}

// handleUpdateInfo tells an agent what binary this server has for its
// platform. The sha256 is what the agent compares against itself; version is
// for humans. 404 means this server bundles nothing for that platform.
func (app *App) handleUpdateInfo(w http.ResponseWriter, r *http.Request) {
	name := binaryName(r.PathValue("os"), r.PathValue("arch"))
	if name == "" {
		http.Error(w, "unsupported platform", http.StatusNotFound)
		return
	}
	if app.cfg.BinDir == "" {
		http.Error(w, "no bundled binaries on this server (build with 'make release' and set BIN_DIR)",
			http.StatusServiceUnavailable)
		return
	}
	path := filepath.Join(app.cfg.BinDir, name)
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		http.Error(w, "binary not bundled: "+name, http.StatusNotFound)
		return
	}
	sum, err := app.binarySum(path, st)
	if err != nil {
		log.Printf("hash %s: %v", path, err)
		http.Error(w, "cannot hash binary", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, updateInfo{
		Version: version,
		SHA256:  sum,
		Size:    st.Size(),
		Path:    "/bin/" + name,
	})
}

// binarySum returns the cached sha256 for path, rehashing when the file has
// changed underneath (a redeployed BIN_DIR).
func (app *App) binarySum(path string, st os.FileInfo) (string, error) {
	key, size, mtime := filepath.Base(path), st.Size(), st.ModTime().UnixNano()
	app.binMu.Lock()
	hit, ok := app.binSums[key]
	app.binMu.Unlock()
	if ok && hit.size == size && hit.mtime == mtime {
		return hit.sum, nil
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return "", err
	}
	app.binMu.Lock()
	app.binSums[key] = binSum{sum: sum, size: size, mtime: mtime}
	app.binMu.Unlock()
	return sum, nil
}

// handleBroadcastUpdate nudges every agent to check for a new binary now
// rather than at its next poll — `hivemind update -a` after a deploy.
func (app *App) handleBroadcastUpdate(w http.ResponseWriter, r *http.Request) {
	app.hub.Broadcast(Event{Type: evAgentUpdate})
	agents, err := app.store.ListAgents()
	if err != nil {
		serverError(w, "broadcast failed", err)
		return
	}
	now, online := app.now(), 0
	for _, a := range agents {
		if now-a.LastSeen <= offlineAfterSec {
			online++
		}
	}
	writeJSON(w, http.StatusOK, map[string]int{"notified": online})
}

// handleBinary serves the cross-compiled agent binaries out of BIN_DIR.
func (app *App) handleBinary(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !binNameRe.MatchString(name) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if app.cfg.BinDir == "" {
		http.Error(w, "no bundled binaries on this server (build with 'make release' and set BIN_DIR)",
			http.StatusServiceUnavailable)
		return
	}
	path := filepath.Join(app.cfg.BinDir, name)
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		http.Error(w, "binary not bundled: "+name, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}
