package arenaconfig

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// packLoaderFiles are the only Arena files allowed to use a pack: the
// pack_file loader and the config field it fills, plus the type of the
// pack-typed request fields v2.10 exported. Those stay for API compatibility,
// so they are deprecated and not to be extended: never add a file here to
// reach a behaviour.
var packLoaderFiles = map[string]bool{
	filepath.Join("arenaconfig", "pack_file.go"):        true,
	filepath.Join("arenaconfig", "types.go"):            true,
	filepath.Join("engine", "deprecated_api.go"):        true,
	filepath.Join("turnexecutors", "deprecated_api.go"): true,
	filepath.Join("generate", "deprecated_api.go"):      true,
}

// packSelectors are the pack type and the PromptKit functions that take one.
var packSelectors = map[string]map[string]bool{
	"prompt": {
		"Pack": true, "LoadPack": true, "CallSites": true, "CallProviderKey": true,
		"ResolveRequirements": true, "NeedsDefaultProvider": true,
	},
	"packspec": {"Pack": true},
}

// A pack is one way to write a configuration. Everything Arena runs must be
// configurable from Go, with no pack involved, so only the pack_file loader
// reads one: it copies what a run uses into the config's own fields, and the
// engine, the turn executors and every command read those. This guard fails
// when any other file uses a pack type, a function that takes one, or
// Config.LoadedPack. See AGENTS.md, "Packs are input, not configuration".
//
// Mutation check: add `_ = cfg.LoadedPack` to any engine file and this fails.
func TestOnlyThePackLoaderReadsPacks(t *testing.T) {
	arenaDir, err := filepath.Abs("..")
	require.NoError(t, err)

	walkErr := filepath.WalkDir(arenaDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "node_modules" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, relErr := filepath.Rel(arenaDir, path)
		require.NoError(t, relErr)
		if packLoaderFiles[rel] {
			return nil
		}
		for _, use := range packUses(t, path) {
			t.Errorf("%s:%s uses %s; only the pack_file loader may read a pack. "+
				"Put what the run needs on arenaconfig.Config instead, so a Go caller can set it "+
				"(see AGENTS.md, \"Packs are input, not configuration\")", rel, use.line, use.what)
		}
		return nil
	})
	require.NoError(t, walkErr)
}

type packUse struct{ line, what string }

func packUses(t *testing.T, path string) []packUse {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	require.NoError(t, err)

	var uses []packUse
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		what := ""
		if sel.Sel.Name == "LoadedPack" {
			what = "Config.LoadedPack"
		} else if x, isIdent := sel.X.(*ast.Ident); isIdent && packSelectors[x.Name][sel.Sel.Name] {
			what = x.Name + "." + sel.Sel.Name
		}
		if what != "" {
			uses = append(uses, packUse{line: strconv.Itoa(fset.Position(sel.Pos()).Line), what: what})
		}
		return true
	})
	return uses
}
