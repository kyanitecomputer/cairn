// Package webui wires the shared core/webui HTTPS server onto the AST2700
// DC-SCM target: it serves the facet single-page app over TLS on :443 (a
// self-signed certificate by default, persisted in the config store, or an
// operator-uploaded pair) and runs an HTTP→HTTPS redirect on :80.
//
// The files of facet are optional: a build with the facetui tag has them, from
// package facetui. No image of this target is built with it while the login still
// takes a fixed password. Without them the server runs for the API, and other
// paths get 404.
//
// This package is only compiled for GOOS=tamago.

//go:build tamago

package webui

import (
	"context"
	"crypto/tls"
	"net/http"

	"src.kyanite.computer/cairn/pkg/facetui"
	"src.kyanite.computer/core/cfgstore"
	corewebui "src.kyanite.computer/core/webui"
	v1 "src.kyanite.computer/schema/gen/go/schema/v1"
)

// httpsPort / redirectPort are the well-known management-UI ports.
const (
	httpsPort    uint16 = 443
	redirectPort uint16 = 80
)

// Options carries what the HTTPS UI server needs from the target.
type Options struct {
	// Store persists the TLS certificate/key (self-signed or uploaded).
	Store *cfgstore.Store
	// Hosts are the certificate SANs (hostname and/or management IP).
	Hosts []string
}

// Bundled reports whether the facet SPA was embedded in this build (facetui
// tag). The target uses it for status reporting; the server serves correctly
// either way.
func Bundled() bool { return facetui.Files() != nil }

// Server serves the facet SPA + ConnectRPC auth over HTTPS and redirects plain
// HTTP to it.
type Server struct {
	cert    tls.Certificate
	handler http.Handler
}

// New builds the UI server, materialising the TLS certificate once (generating
// and persisting a self-signed one on first boot when none is stored) and the
// combined SPA + /api/connect handler.
func New(opt Options) (*Server, error) {
	cert, err := corewebui.Certificate(opt.Store, opt.Hosts)
	if err != nil {
		return nil, err
	}
	auth := corewebui.NewAuthHandler(credentialChecker)
	return &Server{cert: cert, handler: corewebui.Handler(auth, facetui.Files())}, nil
}

// credentialChecker validates web-UI logins. For bring-up it accepts the
// built-in admin/admin (matching the SSH default); wire it to the config store
// / the NATS auth-callout authority during auth hardening.
func credentialChecker(user, pass string) (v1.UserRole, bool) {
	if user == "admin" && pass == "admin" {
		return v1.UserRole_USER_ROLE_ADMIN, true
	}
	return v1.UserRole_USER_ROLE_UNSPECIFIED, false
}

// HTTPS is a supervised service that serves the facet SPA + /api/connect over
// TLS on :443 until ctx is cancelled.
func (s *Server) HTTPS(ctx context.Context) error {
	return corewebui.ListenAndServeTLS(ctx, httpsPort, s.handler, s.cert)
}

// Redirect is a supervised service that permanently redirects plain HTTP on :80
// to the HTTPS origin until ctx is cancelled.
func (s *Server) Redirect(ctx context.Context) error {
	return corewebui.ListenAndServe(ctx, redirectPort, corewebui.RedirectHandler())
}
