// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Command redfishfake serves the Redfish API of cairn's MJ11 provider set on
// the host, with fake board data, over the same post-quantum HTTPS and with
// the same argon2id accounts as the BMC. It exists to run the DMTF validators
// against the real handler without a board.
//
// The administrator is created from -user and the password in the file
// -password-file, so that it does not show up in a process list.
package main

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"

	"src.kyanite.computer/cairn/pkg/devcert"
	"src.kyanite.computer/cairn/pkg/passhash"
	"src.kyanite.computer/cairn/pkg/redfishbmc"
	"src.kyanite.computer/cairn/pkg/redfishbmc/redfishtest"
	"src.kyanite.computer/redfish/auth"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8443", "address to listen on")
	user := flag.String("user", "admin", "administrator account to create")
	pwFile := flag.String("password-file", "", "file holding the administrator's password")
	classical := flag.Bool("allow-classical", false, "also accept clients without a hybrid post-quantum key exchange")
	caOut := flag.String("ca-out", "", "write the self-signed certificates to this file, for clients that verify them")
	flag.Parse()
	if err := run(*listen, *user, *pwFile, *caOut, *classical); err != nil {
		log.Fatal(err)
	}
}

func run(listen, user, pwFile, caOut string, classical bool) error {
	pw, err := os.ReadFile(pwFile)
	if err != nil {
		return fmt.Errorf("-password-file: %w", err)
	}
	hasher, err := passhash.New(passhash.DefaultConfig())
	if err != nil {
		return err
	}
	accounts, err := auth.NewAccountsWith(&auth.Memory{}, hasher)
	if err != nil {
		return err
	}
	if err := accounts.Create(user, strings.TrimSpace(string(pw)), auth.Administrator); err != nil {
		return err
	}
	board := redfishtest.New()
	h, err := redfishbmc.New(board.Config(), accounts)
	if err != nil {
		return err
	}
	certs, _, err := devcert.Provision(devcert.Config{Hosts: []string{"localhost"}})
	if err != nil {
		return err
	}
	if caOut != "" {
		var bundle []byte
		for _, c := range certs {
			bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})...)
		}
		if err := os.WriteFile(caOut, bundle, 0o644); err != nil {
			return err
		}
	}
	cfg := redfishbmc.DefaultServiceConfig()
	cfg.Handler, cfg.Accounts = h, accounts
	cfg.TLS.AllowClassical = classical
	cfg.Certificates = func() ([]tls.Certificate, error) { return certs, nil }
	cfg.Listen = func(int) (net.Listener, error) { return net.Listen("tcp", listen) }
	svc, err := redfishbmc.NewService(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	log.Printf("serving the fake MJ11 Redfish API on https://%s", listen)
	return svc.Run(ctx)
}
