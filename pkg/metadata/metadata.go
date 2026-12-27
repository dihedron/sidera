// Package metadata holds the build information that the linker injects into
// the binary (name, version, commit, build and packaging details) and prints
// it for the version command.
package metadata

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
)

// NOTE: these variables are populated at compile time by using the -ldflags
// linker flag:
//   $> go build -ldflags "-X github.com/dihedron/sidera/pkg/metadata.GitHash=$(hash)"
// in order to get the package path to the GitHash variable to use in the
// linker flag, use the nm utility and look for the variable in the built
// application symbols, then use its path in the linker flag:
//   $> nm ./dist/linux/amd64/sidera | grep GitHash
//   00000000015db9c0 b github.com/dihedron/sidera/pkg/metadata.GitHash

var (
	// Name is the name of the application or plugin.
	Name string
	// Description is a one-liner description of the application or plugin.
	Description string
	// Copyright is the copyright clause of the application or plugin.
	Copyright string
	// License is the license under which the code is released.
	License string
	// LicenseURL is the URL at which the license is available.
	LicenseURL string
	// BuildTime is the time at which the application was built.
	BuildTime string
	// GitTag is the current Git tag (e.g. "1.0.3").
	GitTag string
	// GitBranch is the branch of this version of the application.
	GitBranch string
	// GitCommit is the commit of this version of the application.
	GitCommit string
	// GitTime is the modification time associated with the Git commit.
	GitTime string
	// GitTreeState reports the Git tree state.
	GitTreeState string
	// GoVersion is the version of the Go compiler used in the build process.
	GoVersion string
	// GoOS is the operating system used to build this application; it may differ
	// from that of the compiler in case of cross-compilation (GOOS).
	GoOS string
	// GoOS is the architecture used during the build of this application; it
	// may differ from that of the compiler in case of cross-compilation (GOARCH).
	GoArch string
	// Version is the complete version string of the application.
	Version = "0.0.0"
	// VersionMajor is the major version of the application.
	VersionMajor = "0"
	// VersionMinor is the minor version of the application.
	VersionMinor = "0"
	// VersionPatch is the patch or revision level of the application.
	VersionPatch = "0"
	// Vendor is the name of the vendor or organization responsible for the application.
	Vendor string
	// Maintainer is the name of the person or organization responsible for maintaining the application.
	Maintainer string
	// GoReleaserVersion is the version of goreleaser used in the build process.
	GoReleaserVersion string
	// DotEnvVarName is the name of the environment variable holding the name of the .env file for environment variables lookup.
	DotEnvVarName string
)

// init completes what the linker did not set with what Go recorded in the
// binary: the version of Go, and the system and processor that it was built
// for.
func init() {
	if Name == "" {
		Name = program()
	}

	bi, ok := debug.ReadBuildInfo()
	if !ok {
		slog.Error("no build info available")
		return
	}

	GoVersion = bi.GoVersion

	for _, setting := range bi.Settings {
		switch setting.Key {
		case "GOOS":
			GoOS = setting.Value
		case "GOARCH":
			GoArch = setting.Value
		}
	}
}

// Print writes the one-line version; available, when not empty, is the newer
// version that exists and goes at the end of the line.
func Print(writer io.Writer, available string) {
	note := ""
	if available != "" {
		note = " (" + available + " available)"
	}
	_, _ = fmt.Fprintf(writer,
		"\n  %s v%s.%s.%s (%s - %s/%s) - %s - %s%s\n\n",
		program(),
		VersionMajor,
		VersionMinor,
		VersionPatch,
		GoVersion,
		GoOS,
		GoArch,
		Copyright,
		Description,
		note)
}

// PrintFull writes the version and the build, one entry a line; latest, when
// not empty, is the Latest Version entry that follows the current one.
func PrintFull(writer io.Writer, latest string) {
	entry := func(name, value string) { _, _ = fmt.Fprintf(writer, "  - %-26s: %s\n", name, value) }
	entry("Name", Name)
	entry("Description", Description)
	entry("Copyright", Copyright)
	entry("License", License)
	entry("License URL", LicenseURL)
	entry("Current Version", Version)
	if latest != "" {
		entry("Latest Version", latest)
	}
	entry("Major Version", VersionMajor)
	entry("Minor Version", VersionMinor)
	entry("Patch Version", VersionPatch)
	entry("Vendor", Vendor)
	entry("Maintainer", Maintainer)
	entry("Built on", BuildTime)
	entry("GoReleaser Version", GoReleaserVersion)
	entry("Compiler", GoVersion)
	entry("Operating System", GoOS)
	entry("Architecture", GoArch)
	entry("Git Time", GitTime)
	entry("Git Tag", GitTag)
	entry("Git Branch", GitBranch)
	entry("Git Tree State", GitTreeState)
	entry("Build Commit", GitCommit)
	entry("Variable Name (.env)", DotEnvVarName)
}

// program is the name the program runs as, without directory and, on
// Windows, without ".exe".
func program() string {
	return strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
}
