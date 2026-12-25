// SPDX-License-Identifier: Apache-2.0 OR MIT
// Copyright (c) The Kyanite Authors

package main

import (
	"context"
	"slices"
	"strings"

	"dagger/cairn/internal/dagger"
)

const (
	// facetTag is the build tag that puts the web UI into a build.
	facetTag = "facetui"
	// facetSBOM lists the npm packages in the web UI, which a scan of the ELF
	// cannot see.
	facetSBOM = "facet-bundled.spdx.json"
)

func hasFacet(tags string) bool { return slices.Contains(strings.Split(tags, ","), facetTag) }

// Facet builds the web UI as it is embedded, for a build outside of Dagger:
//
//	dagger call facet export --path pkg/facetui/build
//	go run -tags facetui ./target/sim
func (m *Cairn) Facet(
	ctx context.Context,
	// +defaultPath="."
	src *dagger.Directory,
	// +optional
	facet *dagger.Directory,
) (*dagger.Directory, error) {
	s, err := resolveSources(ctx, "", src, nil, nil, nil, nil, nil, nil, nil, nil, nil, facet)
	if err != nil {
		return nil, err
	}
	return facetBuild(s).Directory("/out/ui"), nil
}

// withFacet adds the web UI to ctr if tags has the tag for it.
func withFacet(ctr *dagger.Container, s *sources, tags string) *dagger.Container {
	if !hasFacet(tags) {
		return ctr
	}
	const dir = "/build/cairn/pkg/facetui/build"
	// An export of Facet in the checkout comes along, though git ignores it.
	return ctr.WithoutDirectory(dir).WithDirectory(dir, facetBuild(s).Directory("/out/ui"))
}

// facetBuild builds the web UI into /out/ui and its SBOM into /out. Files that
// compress are kept only as gzip: brotli saves 80 KB more, but the server could
// not unpack it for a client that wants neither.
func facetBuild(s *sources) *dagger.Container {
	pnpm := dag.HTTP("https://registry.npmjs.org/pnpm/-/pnpm-"+pnpmVersion+".tgz", dagger.HTTPOpts{Checksum: pnpmChecksum})
	return dag.Container().
		From(nodeImage).
		WithMountedFile("/tmp/pnpm.tgz", pnpm).
		WithExec([]string{"sh", "-ec", `mkdir /opt/pnpm
tar -xzf /tmp/pnpm.tgz -C /opt/pnpm --strip-components=1
ln -s /opt/pnpm/bin/pnpm.mjs /usr/local/bin/pnpm
chmod +x /opt/pnpm/bin/pnpm.mjs`}).
		WithMountedCache("/pnpm-store", dag.CacheVolume("cairn-pnpm")).
		WithDirectory("/src/schema", s.facetSchema).
		WithDirectory("/src/facet", s.facet).
		WithWorkdir("/src/facet").
		WithEnvVariable("CI", "1").
		WithEnvVariable("PUBLIC_BOARD_TARGET", "cairn").
		// Another version in package.json would make pnpm fetch that one.
		WithExec([]string{"grep", "-qF", `"packageManager": "pnpm@` + pnpmVersion + `"`, "package.json"}).
		// The version and the SBOM name the commit, which a worktree passed
		// with --facet does not have here.
		WithExec([]string{"sh", "-ec", `git rev-parse -q --verify HEAD >/dev/null 2>&1 && exit
rm -rf .git
git init -q
git add -A
git -c user.name=local -c user.email=local commit -q -m local`}).
		WithExec([]string{"pnpm", "install", "--frozen-lockfile", "--store-dir", "/pnpm-store"}).
		// Other builds use the store too: the build tools must not change it.
		WithoutMount("/pnpm-store").
		WithExec([]string{"pnpm", "build"}).
		WithExec([]string{"node", "scripts/sbom.ts", "/out"}).
		WithExec([]string{"sh", "-ec", `cp -r build /out/ui
cd /out/ui
find . -name '*.br' -delete
find . -name '*.gz' | while read -r f; do rm "${f%.gz}"; done`})
}
