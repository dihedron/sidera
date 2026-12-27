// Package command is sidera's command line: sidera <object> <verb>,
// parsed with go-flags. The process commands (version, completion) live here;
// each object (course, fleet, logbook, ...) gets its package under
// internal/command as its milestone lands (.specs/sidera-plan.md).
package command

import (
	"github.com/dihedron/sidera/internal/command/config"
	"github.com/dihedron/sidera/internal/command/course"
	"github.com/dihedron/sidera/internal/command/fleet"
	"github.com/dihedron/sidera/internal/command/logbook"
	"github.com/dihedron/sidera/internal/command/lsp"
	"github.com/dihedron/sidera/internal/command/module"
	"github.com/dihedron/sidera/internal/command/operation"
	"github.com/dihedron/sidera/internal/command/plugin"
	"github.com/dihedron/sidera/internal/command/serve"
	"github.com/dihedron/sidera/internal/command/version"
)

// Commands is the set of top-level commands.
type Commands struct {
	Completion Completion          `command:"completion" description:"Print the completion script of a shell: bash, fish, powershell or zsh"`
	Config     config.Config       `command:"config" description:"Inspect the configuration of the project"`
	Fleet      fleet.Fleet         `command:"fleet" description:"Inspect the fleet"`
	Operation  operation.Operation `command:"operation" description:"Describe the operations plugins provide"`
	Course     course.Course       `command:"course" description:"Apply and preflight courses"`
	Plugin     plugin.Plugin       `command:"plugin" description:"Install, pin and list plugins"`
	Logbook    logbook.Logbook     `command:"logbook" description:"Inspect the logbook of past runs"`
	LSP        lsp.LSP             `command:"lsp" description:"Speak with an editor: the language server"`
	Module     module.Module       `command:"module" description:"Pin, vendor and list the modules from Git"`
	Serve      serve.Serve         `command:"serve" description:"Serve the pages from which people run courses (preview)"`
	Version    version.Version     `command:"version" description:"Show the version and exit"`
}
