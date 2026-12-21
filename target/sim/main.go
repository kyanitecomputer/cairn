// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

// Command sim runs Cairn on the host, with the wiring of the Gigabyte
// MJ11-EC1 BMC where it is not hardware: telemetry and the logbook, the
// configuration, the supervised services, the console, and Redfish over the
// same post-quantum HTTPS with the same argon2id accounts. The board is the
// fake one of package redfishtest, the store is in RAM, and the sockets are
// the host's. It exists so that what sits on top of the BMC, such as the
// Redfish validators and the web UI, can be developed and tested without one.
//
// Without -admin it behaves like the board: Redfish stays closed until an
// administrator is made on the console with user add. With -admin that
// account exists from the start, with the password of the environment variable
// CAIRN_SIM_ADMIN_PASSWORD or one typed on the terminal.
//
//	go run ./target/sim -admin admin
package main

import (
	"context"
	"crypto/subtle"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"src.kyanite.computer/cairn/pkg/pwprompt"
)

// passwordEnv names the variable that holds the password of -admin.
const passwordEnv = "CAIRN_SIM_ADMIN_PASSWORD"

func main() {
	os.Exit(realMain())
}

func realMain() int {
	cfg := DefaultConfig()
	flag.StringVar(&cfg.Listen, "listen", cfg.Listen, "address of the HTTPS listener")
	flag.StringVar(&cfg.Admin, "admin", "", "create this Administrator at start, with the password of $"+passwordEnv+" or one typed on the terminal")
	flag.StringVar(&cfg.CacheDir, "cache-dir", cfg.CacheDir, "directory that keeps the device certificates between runs")
	flag.BoolVar(&cfg.AllowClassical, "allow-classical", false, "also accept clients without a hybrid post-quantum key exchange")
	caOut := flag.String("ca-out", "", "write the self-signed certificates to this file, for clients that verify them")
	flag.Parse()

	restore, err := rawTerminal(os.Stdin)
	if err == nil {
		defer restore()
	}
	cfg.Password = func() (string, error) { return adminPassword(cfg.Admin, os.Stdin, os.Stderr, err == nil) }
	if err := run(cfg, *caOut); err != nil {
		fmt.Fprintln(os.Stderr, "sim:", err)
		return 1
	}
	return 0
}

func run(cfg Config, caOut string) error {
	s, err := New(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if caOut != "" {
		go func() {
			select {
			case <-s.Ready():
				if err := writeCA(s.CertDir(), caOut); err != nil {
					fmt.Fprintln(os.Stderr, "sim:", err)
				}
			case <-ctx.Done():
			}
		}()
	}
	return s.Run(ctx)
}

// adminPassword returns the password of the administrator name: the one in
// the environment, or one typed twice on in, which must be a terminal in the
// mode of rawTerminal so that nothing is echoed.
func adminPassword(name string, in io.Reader, out io.Writer, terminal bool) (string, error) {
	if pw, ok := os.LookupEnv(passwordEnv); ok {
		return pw, nil
	}
	if !terminal {
		return "", fmt.Errorf("neither $%s nor a terminal to ask on", passwordEnv)
	}
	pw, err := pwprompt.Read(in, out, "Password for "+name+": ")
	if err != nil {
		return "", err
	}
	again, err := pwprompt.Read(in, out, "Repeat the password: ")
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare([]byte(pw), []byte(again)) != 1 {
		return "", errors.New("the passwords differ")
	}
	return pw, nil
}

// writeCA writes the certificates that the files of dir hold to out, as the
// bundle of the CAs that a client verifies them with.
func writeCA(dir, out string) error {
	if dir == "" {
		return errors.New("-ca-out needs the certificates in a cache directory")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*"+certSuffix))
	if err != nil {
		return err
	}
	var bundle []byte
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		for {
			var b *pem.Block
			b, data = pem.Decode(data)
			if b == nil {
				break
			}
			if b.Type == "CERTIFICATE" {
				bundle = append(bundle, pem.EncodeToMemory(b)...)
			}
		}
	}
	return writeFile(out, bundle, 0o644)
}
