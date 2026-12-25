// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

// Package facetui holds the files of the web UI, facet, in builds with the
// facetui tag. Dagger builds them into the directory build, which is not in the
// repository; a build without the tag needs neither it nor Node.js.
package facetui

import "io/fs"

// Files returns the files of the web UI, nil in a build without them. What
// compresses is there only as gzip, with .gz added to its name.
func Files() fs.FS { return files() }
