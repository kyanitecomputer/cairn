// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package redfishunit

import (
	"net/http"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"src.kyanite.computer/core/identity"
	"src.kyanite.computer/core/rpc"
	"src.kyanite.computer/core/session"
	"src.kyanite.computer/core/webui"
	"src.kyanite.computer/schema/gen/go/schema/v1/schemav1connect"
)

// newAPI returns the API of the web UI, for everything below /api. Its accounts
// and sessions are those of Redfish. Without a session a client can only log in,
// and while its password must be changed only do that and log out: this holds for
// every service that is registered here.
func newAPI(id *identity.Store, sessions *session.Table) http.Handler {
	auth := webui.NewSessionAuthHandler(id, sessions)
	server := rpc.NewServer(rpc.Config{Interceptors: []connect.ServerInterceptor{auth.RequireSession()}},
		rpc.Register[schemav1connect.AuthServiceHandler](schemav1connect.RegisterAuthServiceHandler, auth))
	services := webui.NewHandler(server, nil)

	errs := connecthttp.NewErrorWriter(connecthttp.WithRequireConnectProtocolHeader())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A plain 404 could come from something else than the API, and would
		// leave open whether an earlier try of the request was carried out.
		if r.Method == http.MethodPost && !under(r.URL.Path, "/api/connect/"+schemav1connect.AuthServiceName) && errs.IsSupported(r) {
			_ = errs.Write(w, r, connect.NewError(connect.CodeUnimplemented, "this device does not have the service"))
			return
		}
		services.ServeHTTP(w, r)
	})
}
