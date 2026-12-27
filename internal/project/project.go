// Package project puts together what running, checking and testing the courses
// of a project have in common: its modules from Git, its plugins and its fleet.
package project

import (
	"context"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/plugin"
)

// Ops resolves the operation namespaces of plugins that start after the
// loader is made, as the loader checks their versions first.
func Ops(plugins **plugin.Set) lang.Ops {
	return func(ns string) (starlark.StringDict, error) { return (*plugins).Ops(ns) }
}

// Check checks the versions that all the files load declare, before the
// plugins get their settings and before any host is reached.
func Check(l *lang.Loader, files ...string) func(lang.Versions) error {
	return func(v lang.Versions) error { return l.CheckVersions(files, v) }
}

// Git is the loader's callback for @git// loads, from sidera.lock.
func Git(ctx context.Context, root string, cfg *config.Config, offline bool) (func(repo, ref string) (string, error), error) {
	s, err := module.Open(root, cfg, offline, nil)
	if err != nil {
		return nil, err
	}
	return s.Git(ctx), nil
}

// Fleet builds the fleet from sources, or from those of the project, narrowed
// by limit. It also returns the sources.
func Fleet(ctx context.Context, cfg *config.Config, plugins *plugin.Set, sources []string, limit string, maxSteps uint64) (*fleet.Fleet, []string, error) {
	files := cfg.Sources(sources)
	inv, err := lang.LoadFleetSources(files, maxSteps, func(b *fleet.Builder, name string) error {
		return plugins.List(ctx, b, name)
	})
	if err != nil {
		return nil, nil, err
	}
	if limit != "" {
		if inv, err = inv.Limit(limit); err != nil {
			return nil, nil, err
		}
	}
	return inv, files, nil
}
