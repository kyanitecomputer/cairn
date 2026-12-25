// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

//go:build facetui

package facetui

import (
	"embed"
	"io/fs"
)

//go:embed all:build
var build embed.FS

func files() fs.FS {
	sub, err := fs.Sub(build, "build")
	if err != nil {
		panic(err) // only an invalid path fails
	}
	return sub
}
