// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build linux && nethttpomithttp2

package main

// http2Offered is whether the listener may offer HTTP/2 in ALPN, which it
// does unless the build leaves HTTP/2 out, as the image of the board does.
const http2Offered = false
