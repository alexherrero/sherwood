package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/alexherrero/sherwood/internal/config"
	"github.com/alexherrero/sherwood/internal/orders"
)

// The app's shell: templates rendered on the server, and the static files a
// phone needs to install the app. Everything is embedded in the binary.
//
//go:embed templates static
var files embed.FS

// swSource is the service worker. It is served from the root, /sw.js, so its
// scope covers every view; a worker served from /static/ could only control
// pages under /static/.
//
//go:embed sw.js
var swSource []byte

// shellVersionMark in sw.js is replaced with a hash of the static files, so a
// change to any of them changes the worker's bytes, the phone installs the
// new worker, and the worker swaps in a fresh cache.
const shellVersionMark = "__SHELL_VERSION__"

// Paths of the shell's own routes. Neither is a data route: the static files
// and the worker are the same for every request.
const (
	staticPrefix  = "/static/"
	staticPattern = staticPrefix + "{file}"
	workerPath    = "/sw.js"
)

// shellCacheControl lets the browser keep a shell file but ask the server
// whether it changed before using it. Data responses keep no-store.
const shellCacheControl = "private, no-cache"

// view is one of the app's views. Five are tabs in the navigation bar; the
// rest sit under one of them (see tab).
//
// A view not built yet renders the "placeholder" template with a sentence
// saying what it will show. To build one, add templates/views/<name>.html
// defining "content", point the view's content at it, and give it a load
// function that reads the view's data fresh for each request.
type view struct {
	// path is the view's address; Home is "/".
	path string
	// name is the navigation label and the page title.
	name string
	// content names the template in templates/views that fills the layout.
	content string
	// up is where the bar's back link goes until the page script knows where
	// you came from: the page this one sits under. A tab's own view has none.
	up *backLink
	// tab is the path of the tab this view sits under, when it is not a tab
	// itself: that tab is marked current while the view is open.
	tab string
	// load returns what content renders, read fresh on every request.
	load func(s *Server, r *http.Request) (any, error)
}

var views = []view{
	{path: "/", name: "Home", content: "home", load: loadHome},
	{path: approvalsPath, name: "Orders", content: "orders", load: loadOrders},
	{path: "/portfolio", name: "Holdings", content: "portfolio", load: loadPortfolio},
	{path: activityPath, name: "Activity", content: "activity", load: loadActivity},
	{path: settingsPath, name: "Settings", content: "settings", load: loadSettings},
}

// stockView is Stock Detail, one page per stock under Portfolio. It is not
// in views, which lists pages with one fixed address each.
var stockView = view{path: stockPrefix + "{symbol}", name: "Stock", content: "stock", tab: "/portfolio",
	up: &backLink{Path: "/portfolio", Name: "Holdings"}, load: loadStock}

// strategiesView lists the strategies, as the middle segment of Holdings.
var strategiesView = view{path: strategiesPath, name: "Strategies", content: "strategies", tab: "/portfolio", load: loadStrategiesPage}

// backLink is the back link in the bar at the top of a page.
type backLink struct{ Path, Name string }

// feedPath was the Feed view's address; it now forwards to Portfolio's AI
// Ideas, which shows the same candidates.
const feedPath = "/feed"

// ideasPath is Portfolio's AI Ideas segment.
const ideasPath = "/portfolio?show=" + showIdeas

// redirectFeed sends a request for the old Feed view on to AI Ideas, keeping
// a watchlist tap's outcome.
func redirectFeed(w http.ResponseWriter, r *http.Request) {
	to := ideasPath
	if res := r.URL.Query().Get("watch"); res != "" {
		to += "&watch=" + url.QueryEscape(res)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// tab is one link in the navigation bar.
type tab struct {
	path  string
	label string
	// icon names the inline SVG the layout draws above the label.
	icon string
}

// tabs are the navigation bar's links, in order. Each is a view's path.
var tabs = []tab{
	{path: "/", label: "Home", icon: "home"},
	{path: approvalsPath, label: "Orders", icon: "approve"},
	{path: "/portfolio", label: "Holdings", icon: "portfolio"},
	{path: activityPath, label: "Activity", icon: "activity"},
	{path: settingsPath, label: "Settings", icon: "settings"},
}

// tabOf is the path of the tab marked current while v is open.
func (v view) tabOf() string {
	if v.tab != "" {
		return v.tab
	}
	return v.path
}

// pattern is the mux pattern for a view's path. The home page matches "/"
// exactly, not every path.
func (v view) pattern() string {
	if v.path == "/" {
		return "/{$}"
	}
	return v.path
}

// titled is view data that names its own page, such as a stock's symbol.
type titled interface{ PageTitle() string }

// planned is view data that already holds the orders' plan.
type planned interface{ waiting() int }

// navItem is one link in the navigation bar.
type navItem struct {
	Path    string
	Name    string
	Icon    string
	Current bool
	// Waiting is how many orders you have not decided on, on the Orders tab
	// only.
	Waiting int
}

// page is what the layout renders.
type page struct {
	// Title is the view's name.
	Title string
	// Back is the bar's back link, or nil on a tab's own page.
	Back *backLink
	// Nav lists the five tabs, with the current one marked.
	Nav []navItem
	// Live is true in live mode; the header names the mode in words.
	Live bool
	// Token goes in a hidden csrf_token field on every form.
	Token string
	// Data is what the view's load function returned.
	Data any
}

// pages holds one template set per view template: the layout plus that
// view's "content".
var pages = mustParsePages()

func mustParsePages() map[string]*template.Template {
	p, err := parsePages()
	if err != nil {
		panic(err) // the templates are embedded; a parse error is a build mistake
	}
	return p
}

func parsePages() (map[string]*template.Template, error) {
	layout, err := template.ParseFS(files, "templates/layout.html")
	if err != nil {
		return nil, err
	}
	names, err := fs.Glob(files, "templates/views/*.html")
	if err != nil {
		return nil, err
	}
	out := make(map[string]*template.Template, len(names))
	for _, n := range names {
		t, err := layout.Clone()
		if err != nil {
			return nil, err
		}
		if t, err = t.ParseFS(files, n); err != nil {
			return nil, err
		}
		out[strings.TrimSuffix(path.Base(n), ".html")] = t
	}
	return out, nil
}

// shellFile is one static file, ready to serve.
type shellFile struct {
	body  []byte
	ctype string
	etag  string
}

// shell is the static files by name, and the worker with its version filled
// in.
type shellSet struct {
	static map[string]shellFile
	worker shellFile
}

var shell = mustLoadShell()

var shellTypes = map[string]string{
	".css":         "text/css; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".webmanifest": "application/manifest+json",
}

func mustLoadShell() shellSet {
	s, err := loadShell()
	if err != nil {
		panic(err) // the files are embedded; a missing type is a build mistake
	}
	return s
}

func loadShell() (shellSet, error) {
	entries, err := fs.ReadDir(files, "static")
	if err != nil {
		return shellSet{}, err
	}
	set := shellSet{static: make(map[string]shellFile, len(entries))}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	version := sha256.New()
	for _, n := range names {
		body, err := fs.ReadFile(files, "static/"+n)
		if err != nil {
			return shellSet{}, err
		}
		ctype, ok := shellTypes[path.Ext(n)]
		if !ok {
			return shellSet{}, fmt.Errorf("web: static/%s has no known content type", n)
		}
		set.static[n] = shellFile{body: body, ctype: ctype, etag: etagOf(body)}
		_, _ = fmt.Fprintf(version, "%s\x00%d\x00", n, len(body))
		_, _ = version.Write(body)
	}
	v := hex.EncodeToString(version.Sum(nil))[:16]
	if !bytes.Contains(swSource, []byte(shellVersionMark)) {
		return shellSet{}, fmt.Errorf("web: sw.js has no %s mark", shellVersionMark)
	}
	worker := bytes.ReplaceAll(swSource, []byte(shellVersionMark), []byte(v))
	set.worker = shellFile{body: worker, ctype: shellTypes[".js"], etag: etagOf(worker)}
	return set, nil
}

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:])[:32] + `"`
}

// mountShell registers the views, the static files and the worker.
func (s *Server) mountShell() {
	for _, v := range views {
		s.HandleRead(v.pattern(), s.viewHandler(v))
	}
	s.HandleRead(stockView.pattern(), s.viewHandler(stockView))
	s.HandleRead(strategiesView.pattern(), s.viewHandler(strategiesView))
	s.HandleRead(bookPageView.pattern(), s.viewHandler(bookPageView))
	// The old Orders address is a redirect, not a page, so it is not listed
	// with the read routes; the guards still wrap it.
	s.mux.Handle(http.MethodGet+" "+ordersPath, http.HandlerFunc(redirectOrders))
	s.mux.Handle(http.MethodGet+" "+feedPath, http.HandlerFunc(redirectFeed))
	s.HandleRead(staticPattern, http.HandlerFunc(serveStatic))
	s.HandleRead(workerPath, http.HandlerFunc(serveWorker))
}

// viewHandler renders a view in the layout. The page is built in full before
// anything is written, so a failure is a clean error page, never half a page.
func (s *Server) viewHandler(v view) http.Handler {
	t, ok := pages[v.content]
	if !ok {
		panic("web: no template for view content " + v.content)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := v.load(s, r)
		if errors.Is(err, errNotFound) {
			refuse(w, r, "no such page", http.StatusNotFound, "There is no such page.")
			return
		}
		if err != nil {
			refuse(w, r, "the view failed", http.StatusInternalServerError,
				"This page could not be loaded. Try again.")
			return
		}
		waiting, err := s.waitingCount(r, data)
		if err != nil {
			refuse(w, r, "the view failed", http.StatusInternalServerError,
				"This page could not be loaded. Try again.")
			return
		}
		nav := make([]navItem, len(tabs))
		for i, tb := range tabs {
			nav[i] = navItem{Path: tb.path, Name: tb.label, Icon: tb.icon, Current: tb.path == v.tabOf()}
			if tb.path == approvalsPath {
				nav[i].Waiting = waiting
			}
		}
		var buf bytes.Buffer
		title := v.name
		if t, ok := data.(titled); ok {
			title = t.PageTitle()
		}
		err = t.ExecuteTemplate(&buf, "layout", page{Title: title, Back: v.up, Nav: nav, Live: s.mode == config.ModeLive, Token: Token(r), Data: data})
		if err != nil {
			refuse(w, r, "the view failed", http.StatusInternalServerError,
				"This page could not be loaded. Try again.")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = buf.WriteTo(w)
	})
}

// waitingCount is how many orders go out, or would, that you have not decided
// on, read fresh for the Orders tab's badge on every page. It matches the count
// Orders shows; if that can't be worked out, it counts every waiting order, so
// a fault there never takes the other pages down.
func (s *Server) waitingCount(r *http.Request, data any) (int, error) {
	if p, ok := data.(planned); ok {
		return p.waiting(), nil // the page has already worked it out
	}
	plan, err := s.plan(r.Context())
	if err == nil {
		return plan.waiting(), nil
	}
	s.logger.Error("orders not planned for the badge", "reason", err.Error())
	var n int
	err = s.store.Reader().QueryRowContext(r.Context(),
		`SELECT count(*) FROM orders WHERE state = ?`, string(orders.AwaitingApproval)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("web: counting orders waiting for approval: %w", err)
	}
	return n, nil
}

func serveStatic(w http.ResponseWriter, r *http.Request) {
	f, ok := shell.static[r.PathValue("file")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	serveShellFile(w, r, f)
}

func serveWorker(w http.ResponseWriter, r *http.Request) {
	serveShellFile(w, r, shell.worker)
}

// serveShellFile answers with a shell file under its own cache rule, in
// place of the default no-store. ServeContent answers If-None-Match with 304.
func serveShellFile(w http.ResponseWriter, r *http.Request, f shellFile) {
	h := w.Header()
	h.Set("Content-Type", f.ctype)
	h.Set("Cache-Control", shellCacheControl)
	h.Set("ETag", f.etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.body))
}
