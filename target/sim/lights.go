// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux

package main

import "src.kyanite.computer/cairn/pkg/indicator"

// lights are LEDs that nobody sees. The console and Redfish tell what they do.
type lights struct{}

func (lights) Open() (indicator.Driver, error) { return lights{}, nil }

func (lights) Set(indicator.LED, bool) error { return nil }
func (lights) Held() (bool, error)           { return false, nil }
