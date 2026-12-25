// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build !facetui

package facetui

import "io/fs"

func files() fs.FS { return nil }
