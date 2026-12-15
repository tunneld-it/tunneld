.PHONY: all check clean fmt fmt-check vet vet-every-os build binary binaries host npm-packages npm-proto licenses image windows test race e2e run ttyshim ttyshim-check shim-test proto proto-check

# tunneld and its dependencies are pure Go. Forcing CGO off keeps every build
# identical across hosts, produces a dependency-free binary that runs on a
# scratch/distroless base, and sidesteps broken toolchains (e.g. windows-11-arm
# runners ship an x86_64 gcc that can't assemble runtime/cgo's arm64 stubs).
export CGO_ENABLED = 0

# The release a binary reports from `tunneld version`, stamped through the
# ldflag v1alpha1/version.go documents. CI passes the exact tag; here git
# describe gives the nearest tag, plus distance and -dirty when the build is
# off a commit or an uncommitted tree, so the binary says so. Override on the
# command line to stamp something else: make binaries VERSION=v0.0.19.
# Outside a checkout it is empty and the binary falls back to build info.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)

# Default: everything CI runs except the race lane (needs a C toolchain — run
# `make race` for it) and the auto-bump release step.
all: fmt-check vet build windows test e2e

# Compose the common pre-push checklist. Mirrors the CI matrix.
check: fmt-check vet windows test e2e

# gofmt the tree in place.
fmt:
	gofmt -w .

# Fail if anything in the tree is not gofmt-clean.
fmt-check:
	@out=$$(gofmt -l .); \
	if [ -n "$$out" ]; then echo "gofmt found unformatted files:"; echo "$$out"; exit 1; fi

# Static analysis across every package.
vet:
	go vet ./...

# vet for linux, darwin and windows on the host's architecture: what each
# Linux CI cell runs, so every target is vetted on Linux and the macOS and
# Windows cells vet nothing.
vet-every-os:
	for goos in linux darwin windows; do GOOS=$$goos go vet ./... || exit 1; done

# Build the whole module for the host platform.
build:
	go build ./...

# Build just the tunneld binary into the working directory.
binary:
	go build -o tunneld .

# Build the tunneld binary for every platform the npm package ships, into
# dist/. Targets are named the way node names platforms — process.platform,
# then process.arch — so the launcher finds its binary by string
# concatenation. The rule maps that name back to Go's: the first word is GOOS
# once win32 becomes windows, the second is GOARCH once x64 becomes amd64,
# and win32 carries .exe, which basename strips before the split. -trimpath
# keeps build paths out of the binary so the same source gives the same bytes
# on any host; VERSION is stamped so `tunneld version` names the release.
PLATFORMS := linux-x64 linux-arm64 darwin-x64 darwin-arm64 win32-x64 win32-arm64
BINARIES := $(foreach p,$(PLATFORMS),dist/tunneld-$(p)$(if $(findstring win32,$(p)),.exe))

# Wipes dist/ first so nothing stale ships alongside — the npm package
# globs dist/*, and a renamed platform would otherwise leave its old binary
# behind. Building one binary by name does not wipe the others.
binaries:
	rm -rf dist
	$(MAKE) $(BINARIES)

# Just this machine's, by the same name, and without wiping the others: what
# `npm run dev` builds before handing the launcher its arguments. The host is
# go env's, mapped to node's names the other way round.
HOST := $(subst windows,win32,$(shell go env GOOS))-$(subst amd64,x64,$(shell go env GOARCH))

host: dist/tunneld-$(HOST)$(if $(findstring win32,$(HOST)),.exe)

.PHONY: $(BINARIES)

# One npm package per platform, @tunneld-it/tunneld-<platform>, from what
# `make binaries licenses` left in dist/: the binary under the name the
# launcher looks for (tunneld, or tunneld.exe on win32), the licences, and
# tunneld's own package.json made over for the platform: its name, version,
# description, os and cpu, the os and cpu having npm install it on its own
# host only, and without what only the launcher package has (its bin,
# scripts, files and dependencies).
# The release publishes these, then tunneld with them as optionalDependencies
# at the same version; see v1/v1.cjs. Node's names are npm's os and cpu, so a
# platform splits on its dash. VERSION is the tag; npm's version drops the v.
# TODO: win32 is left off npm while npm takes tens of minutes to validate a
# Windows executable; the binaries still ship on the GitHub release.
# NPM_PLATFORMS := $(PLATFORMS)
NPM_PLATFORMS := $(filter-out win32-%,$(PLATFORMS))
NPM_PACKAGES := $(NPM_PLATFORMS:%=dist/npm/%)

npm-packages: $(NPM_PACKAGES)

.PHONY: $(NPM_PACKAGES)
$(NPM_PACKAGES): dist/npm/%:
	rm -rf $@ && mkdir -p $@
	cp dist/tunneld-$*$(if $(findstring win32,$*),.exe) $@/tunneld$(if $(findstring win32,$*),.exe)
	cp LICENSE dist/THIRD_PARTY_LICENSES $@/
	jq --arg name '@tunneld-it/tunneld-$*' --arg version '$(VERSION:v%=%)' \
	  --arg os '$(word 1,$(subst -, ,$*))' --arg cpu '$(word 2,$(subst -, ,$*))' \
	  'del(.bin, .exports, .scripts, .files, .directories, .engines, .type, .optionalDependencies, .peerDependencies, .peerDependenciesMeta) | .name = $$name | .version = $$version | .description = "The tunneld binary for \($$os) \($$cpu), installed by the tunneld package." | .os = [$$os] | .cpu = [$$cpu]' \
	  package.json > $@/package.json
# @tunneld-it/tunneld-proto, from what `make proto` left in gen/es: the hooks
# service's JavaScript and declarations, the licence, and tunneld's own
# package.json made over for it: its name, version and description, an ES
# module exporting the service, and the protobuf runtime protoc-gen-es
# generated for (buf.gen.yaml pins the generator at PROTOBUF_ES), without
# what only the launcher package has. publish.yml publishes it beside
# tunneld. VERSION is the tag; npm's version drops the v.
PROTOBUF_ES := 2.17.0

npm-proto: dist/npm/proto

.PHONY: dist/npm/proto
dist/npm/proto:
	rm -rf $@ && mkdir -p $@
	cp -R gen/es/. $@/
	cp LICENSE $@/
	jq --arg name '@tunneld-it/tunneld-proto' --arg version '$(VERSION:v%=%)' \
	  --arg module './tunneld/hooks/v1/hooks_pb' --arg protobuf '^$(PROTOBUF_ES)' \
	  'del(.bin, .exports, .scripts, .files, .directories, .engines, .type, .optionalDependencies, .peerDependencies, .peerDependenciesMeta) | .name = $$name | .version = $$version | .description = "The tunneld hooks service, generated by protoc-gen-es for @bufbuild/protobuf and Connect." | .type = "module" | .exports = {"types": "\($$module).d.ts", "default": "\($$module).js"} | .dependencies = {"@bufbuild/protobuf": $$protobuf}' \
	  package.json > $@/package.json

$(BINARIES): dist/tunneld-%:
	GOOS=$(subst win32,windows,$(word 1,$(subst -, ,$(basename $*)))) \
	GOARCH=$(subst x64,amd64,$(word 2,$(subst -, ,$(basename $*)))) \
	go build -trimpath \
	  -ldflags="-s -w -X github.com/tunneld-it/tunneld/v1alpha1.version=$(VERSION)" \
	  -o $@ .

# The license notices of everything a release binary links, in one file beside
# the binaries: the Go standard library's, then every module's, each as its
# authors wrote it. Most of what tunneld links is MIT, BSD or Apache-2.0, and
# those ask for their notices to travel with a redistributed binary, which
# every release is — cloudflared (Apache-2.0) among them.
#
# The modules come from the source through go list rather than from built
# binaries, so this runs anywhere without building six of them, and they are
# the union over PLATFORMS, since one file covers all six: a module only the
# Windows build links still ships. Only a module's root is read, which is what
# its zip carries, and a module with no notice there fails the target — a new
# dependency cannot reach a release without one. Each go list sits in an
# assignment rather than a pipe, because sh has no pipefail and a failure
# inside one would leave a file that is quietly short. Not wiped by `binaries`
# because it is not one of them; run both for a hand publish.
GOPLATFORMS := $(foreach p,$(PLATFORMS),$(subst win32,windows,$(word 1,$(subst -, ,$(p))))/$(subst x64,amd64,$(word 2,$(subst -, ,$(p)))))
NOTICES := -iname 'LICEN[CS]E*' -o -iname 'COPYING*' -o -iname 'NOTICE*'
RULE := ================================================================================

licenses:
	@mkdir -p dist
	@set -eu; \
	mods=; \
	for p in $(GOPLATFORMS); do \
	  mods="$$mods $$(GOOS=$${p%/*} GOARCH=$${p#*/} go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}' .)"; \
	done; \
	listed=$$(go list -m -f '{{.Path}} {{.Version}} {{.Dir}}' $$(printf '%s\n' $$mods | sort -u)); \
	{ \
	  echo "tunneld is licensed under GPL-2.0-or-later; see LICENSE in its source."; \
	  echo "Its binaries also carry the Go standard library and the modules below,"; \
	  echo "whose license notices follow, each as its authors wrote it."; \
	  printf '\n%s\nGo %s: the standard library and runtime\n\n' '$(RULE)' "$$(go env GOVERSION)"; \
	  cat "$$(go env GOROOT)/LICENSE"; \
	  echo "$$listed" | while read -r path version dir; do \
	    files=$$(find "$$dir" -maxdepth 1 -type f \( $(NOTICES) \) | sort); \
	    if [ -z "$$files" ]; then echo "licenses: $$path $$version carries no license notice" >&2; exit 1; fi; \
	    for f in $$files; do \
	      printf '\n%s\n%s %s: %s\n\n' '$(RULE)' "$$path" "$$version" "$${f##*/}"; \
	      cat "$$f"; \
	    done; \
	  done; \
	  printf '\n%s\nncurses: the xterm-256color terminfo entry in the Linux binaries\n\n' '$(RULE)'; \
	  cat v1alpha1/attach/shell/ttyshim/NOTICE.ncurses; \
	} > dist/THIRD_PARTY_LICENSES.tmp; \
	mv dist/THIRD_PARTY_LICENSES.tmp dist/THIRD_PARTY_LICENSES

# The hooks service's Go, and its JavaScript with declarations under gen/es,
# generated from proto/ into the gen/ committed beside it, by buf and the
# protoc plugins at the versions buf.gen.yaml pins.
proto:
	go run github.com/bufbuild/buf/cmd/buf@v1.57.0 generate

# A regeneration that must match what is committed.
proto-check: proto
	git diff --exit-code -- gen/

# The terminal shim (v1alpha1/attach/shell/ttyshim), rebuilt in Docker into
# the objects committed beside its source; each build is gated by symbols.sh.
ttyshim:
	sh v1alpha1/attach/shell/ttyshim/build.sh amd64
	sh v1alpha1/attach/shell/ttyshim/build.sh arm64

# What CI runs: a rebuild that must match what is committed, and the gate's
# own test.
ttyshim-check: ttyshim
	git diff --exit-code -- v1alpha1/attach/shell/ttyshim/
	sh v1alpha1/attach/shell/ttyshim/negative.sh amd64

# The shim's real-program tests on both C libraries, in containers that have
# the programs: Alpine's busybox and musl, Debian's vim, less and glibc.
GO_VERSION := $(shell awk '/^go /{print $$2}' go.mod)
shim-test:
	docker run --rm -v "$(CURDIR)":/w -w /w -e CGO_ENABLED=0 golang:$(GO_VERSION)-alpine sh -euc \
	  'apk add --no-cache bash less python3 busybox-static nodejs >/dev/null; go test -count=1 -run "Shim|Page|Object" ./v1alpha1/attach/shell/...'
	docker run --rm -v "$(CURDIR)":/w -w /w -e CGO_ENABLED=0 golang:$(GO_VERSION)-bookworm sh -euc \
	  'apt-get -qq update && apt-get -qq install -y --no-install-recommends vim-tiny less python3 busybox-static nodejs >/dev/null; go test -count=1 -run "Shim|Page|Object" ./v1alpha1/attach/shell/...'

# Cross-compile + vet for Windows. A build-only smoke so the binary doesn't
# quietly stop building on the other major target.
windows:
	GOOS=windows go vet ./...
	GOOS=windows go build ./...

# Unit tests: every package's own *_test.go, plus the godoc examples in lib.
# Not ./... — that reaches e2e/, whose live row creates a real tunnel, and the
# examples are programs the e2e harness drives, not packages with tests. The
# unit lane stays offline; `make e2e` is the target that goes out.
#
# Then the npm launcher's, under node's own runner: v1/v1.cjs is a source
# file like any other, so its tests are unit tests like any other. Every case
# builds its own package tree in a temporary directory with a stand-in
# binary, so none needs a Go build or touches the real cache directory.
test:
	go test . ./v1/... ./v1alpha1/...
	node --test v1/v1.test.cjs

# The unit packages under the race detector — the same lane CI runs, runnable
# locally to reproduce a CI race find. The recipe-line CGO_ENABLED=1 overrides
# the global export above: the detector links through cgo. Kept out of `all`
# for that reason — it is the one target needing a C toolchain.
#
# The same package list as `test`, for the same reason and one more. The e2e
# harness builds tunneld and every example with a plain `go build` and drives
# them as child processes, so the detector would instrument the harness and
# never the binaries it is testing: a minute of build work per push that could
# not find a race if there were one. The live row would also create a second
# tunnel to re-check what the e2e lane already did.
race:
	CGO_ENABLED=1 go test -race . ./v1/... ./v1alpha1/...

# End-to-end: the harness builds the tunneld binary and every example binary and
# drives them. -count=1 disables go test caching, since the harness builds those
# at runtime and the cache key wouldn't otherwise pick up source changes.
#
# One row runs live and creates a real tunnel, so this target needs the public
# internet. `go test -short ./e2e` is the same lane without it.
e2e:
	go test -count=1 -v ./e2e

# Run an example by name:
#   make run basic
#   make run multi-origin
#   make run attach
#
# Examples are real programs: each starts the origins it exposes, opens a
# tunnel, and blocks until interrupted. Nothing else needs to be running —
# except `attach`, whose origin is a container it cannot spawn, so it wants
# `docker run -d --rm --name tunneld-demo -it alpine sh` first.
#
# Only bare words forward — make reads a leading -- as one of its own options,
# so anything with flags goes through go run directly:
#   go run ./examples/basic --url http://localhost:8080
#   go run . --url http://localhost:3000
run: image
	cd examples/$(word 2,$(MAKECMDGOALS)) && go run . $(wordlist 3,$(words $(MAKECMDGOALS)),$(MAKECMDGOALS))

# Swallow the example name and forwarded args (extra goals) so make doesn't error.
%:
	@:

# Build the container image for the host platform. CI builds it multi-arch and
# pushes to ghcr; this is the same Dockerfile, so a local build catches a break
# before a tag does.
image:
	docker build --build-arg VERSION=$(VERSION) -t tunneld:local .

# Remove what building and running leave behind.
#
# Everything is named, never swept: `docker system prune` would take containers
# and volumes this repo never created, and a clean target that can ruin an
# unrelated afternoon is one nobody runs.
#
# Every cached tunnel spec on the machine goes, not just this project's. The
# cache is one flat directory of files named for the run that wrote them — the
# working directory and the origins, hashed — so nothing in it says which
# project a file came from, and a clean that removed some and left others would
# be the harder behaviour to explain.
#
# The compose example keeps a cache in a named volume, which is what
# `down --volumes` removes; the example's own teardown deliberately does not
# pass that flag, because there the point is to keep it between runs.
#
# Each docker line is prefixed with - so a machine without docker, or a stack
# that was already down, still finishes the rest.
clean:
	rm -f tunneld tunneld.exe
	rm -rf dist
	rm -rf "$$HOME/Library/Caches/tunneld" "$${XDG_CACHE_HOME:-$$HOME/.cache}/tunneld"
	go clean -testcache
	-docker compose -p tunneld-example down --volumes --remove-orphans 2>/dev/null
	-docker rm -f tunneld-example 2>/dev/null
	-docker image rm -f tunneld:local 2>/dev/null
	rm -rf $${TMPDIR:-/tmp}/tunneld-example-*
