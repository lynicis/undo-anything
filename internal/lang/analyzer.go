// Package lang supplies optional evidence, never replacement text.
package lang

import (
	"context"
	"errors"
	"go/token"
	"go/types"
	"os"
	"path/filepath"

	"golang.org/x/tools/go/packages"
	"undoanything/internal/domain"
)

type LanguageAnalyzer interface {
	References(context.Context, string, []string) ([]domain.Reference, error)
}

func Analyzer(name string) LanguageAnalyzer {
	switch name {
	case "go":
		return goAnalyzer{}
	case "typescript", "python":
		return imports(name)
	}
	return nil
}

type goAnalyzer struct{}

func (goAnalyzer) References(ctx context.Context, dir string, paths []string) ([]domain.Reference, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	cfg := &packages.Config{Context: ctx, Dir: root, Fset: fset, Mode: packages.LoadSyntax, Tests: true,
		BuildFlags: []string{"-mod=readonly", "-buildvcs=false"},
		Env:        append(os.Environ(), "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOTOOLCHAIN=local", "GOPACKAGESDRIVER=off", "GOPROXY=off", "GONOPROXY=none", "GOVCS=*:off", "GOSUMDB=off", "GOTELEMETRY=off", "CGO_ENABLED=0")}
	pkgs, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, p := range paths {
		allowed[p] = true
	}
	site := func(pos token.Pos) domain.Location {
		p := fset.PositionFor(pos, false)
		rel, err := filepath.Rel(root, p.Filename)
		if err != nil || !allowed[rel] {
			return domain.Location{}
		}
		return domain.Location{Path: rel, Line: p.Line - 1}
	}
	var refs []domain.Reference
	incomplete := len(pkgs) == 0
	for _, pkg := range pkgs {
		if len(pkg.Errors) > 0 {
			incomplete = true
		}
		if pkg.TypesInfo == nil {
			continue
		}
		for ident, obj := range pkg.TypesInfo.Uses {
			if obj.Pkg() == nil || !obj.Pos().IsValid() {
				continue
			}
			switch obj.(type) {
			case *types.Func, *types.TypeName, *types.Const, *types.Var:
			default:
				continue
			}
			def, use := site(obj.Pos()), site(ident.Pos())
			if def.Path != "" && use.Path != "" {
				refs = append(refs, domain.Reference{Definition: def, Use: use, Symbol: obj.Name()})
			}
		}
	}
	if incomplete {
		return refs, errors.New("incomplete Go type information")
	}
	return refs, nil
}
