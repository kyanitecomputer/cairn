// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishunit

import (
	"net/http"
	"strings"

	"src.kyanite.computer/cairn/pkg/config"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/core/webui/static"
	"src.kyanite.computer/redfish/auth"
)

// front gives each request to Redfish or the web UI, by its path. It is not an
// http.ServeMux, which redirects paths such as //redfish and so would change
// what Redfish answers.
type front struct {
	cfg     *config.Manager
	redfish http.Handler
	// ui and api, what is below /api, are nil if the image has no web UI.
	ui, api http.Handler
}

func newFront(cfg Config, redfish http.Handler, api func() http.Handler) (*front, error) {
	f := &front{cfg: cfg.Cfg, redfish: redfish}
	if cfg.WebUI != nil {
		ui, err := static.New(cfg.WebUI)
		if err != nil {
			return nil, err
		}
		f.ui, f.api = ui, api()
	}
	return f, nil
}

func (f *front) webUI() bool { return f.ui != nil && f.cfg.WebUIEnabled() }

// enabled tells whether there is anything to serve.
func (f *front) enabled() bool { return f.cfg.RedfishEnabled() || f.webUI() }

// offers names what a listening svc offers, if the image has a choice.
func (f *front) offers(svc *redfishbmc.Service) string {
	if st, _ := svc.Status(); f.ui == nil || st != redfishbmc.StateListening {
		return ""
	}
	var names []string
	if f.cfg.RedfishEnabled() {
		names = append(names, "Redfish")
	}
	if f.webUI() {
		names = append(names, "web UI")
	}
	return " (" + strings.Join(names, ", ") + ")"
}

// ServeHTTP implements http.Handler. While the web UI is off, Redfish answers
// everything, as in an image without one.
func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	web := f.webUI()
	switch {
	case !web || under(r.URL.Path, "/redfish"):
		if !f.cfg.RedfishEnabled() {
			http.NotFound(w, r)
			return
		}
		f.redfish.ServeHTTP(w, r)
	case under(r.URL.Path, "/api"):
		f.api.ServeHTTP(w, r)
	default:
		f.ui.ServeHTTP(w, r)
	}
}

// under reports whether path is dir or below it.
func under(path, dir string) bool {
	rest, ok := strings.CutPrefix(path, dir)
	return ok && (rest == "" || rest[0] == '/')
}

// newRedirect returns the service that sends browsers from port 80 to HTTPS. It
// is open while main listens and the web UI is on, nil if it never is.
func newRedirect(cfg Config, accounts auth.AccountStore, main *redfishbmc.Service) (*redfishbmc.Service, error) {
	if cfg.WebUI == nil || cfg.NoRedirect {
		return nil, nil
	}
	return redfishbmc.NewService(redfishbmc.ServiceConfig{
		Name:     "http-redirect",
		Plain:    true,
		Handler:  static.Redirect(),
		Accounts: accounts,
		Listen:   cfg.ListenHTTP,
		Enabled: func() bool {
			st, _ := main.Status()
			return cfg.Cfg.WebUIEnabled() && st == redfishbmc.StateListening
		},
	})
}
