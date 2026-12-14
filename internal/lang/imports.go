package lang

import (
	"context"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/lynicis/undoanything/internal/domain"
)

type imports string

var tsDecl = regexp.MustCompile(
	`^export\s+(?:declare\s+)?(?:async\s+)?(?:const|let|var|enum|interface|type|class|function)\s+([\w$]+)`,
)
var tsImport = regexp.MustCompile(`^\s*import\s+(?:type\s+)?\{([^}]+)\}\s*from\s*['"](\.[^'"]+)['"]`)
var pyDecl = regexp.MustCompile(
	`^(?:(?:(?:async\s+)?def|class)\s+([A-Za-z_]\w*)\s*[:(]|([A-Za-z_]\w*)\s*(?::[^=]+)?=[^=])`,
)
var pyImport = regexp.MustCompile(`^\s*from\s+([.\w]+)\s+import\s+([^#]+)`)

type importUse struct {
	modules []string
	name    string
	site    domain.Location
}

func (kind imports) References(ctx context.Context, dir string, paths []string) ([]domain.Reference, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	defs := map[string]domain.Location{}
	var uses []importUse
	decl, imp := tsDecl, tsImport
	if kind == pythonLanguage {
		decl, imp = pyDecl, pyImport
	}
	for _, file := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ext := path.Ext(file)
		if kind == pythonLanguage && ext != ".py" || kind == "typescript" && ext != ".ts" && ext != ".tsx" {
			continue
		}
		data, err := root.ReadFile(file)
		if err != nil {
			return nil, err
		}
		uses = kind.scanFile(file, data, decl, imp, defs, uses)
	}
	return resolveImports(defs, uses), nil
}

func resolveImports(defs map[string]domain.Location, uses []importUse) []domain.Reference {
	var refs []domain.Reference
	for _, u := range uses {
		for _, module := range u.modules {
			if def, ok := defs[module+":"+u.name]; ok {
				refs = append(refs, domain.Reference{Definition: def, Use: u.site, Symbol: u.name})
				break
			}
		}
	}
	return refs
}

func (kind imports) scanFile(
	file string, data []byte, decl, imp *regexp.Regexp, defs map[string]domain.Location, uses []importUse,
) []importUse {
	for line, text := range strings.Split(string(data), "\n") {
		site := domain.Location{Path: file, Line: line}
		if match := decl.FindStringSubmatch(text); match != nil {
			defs[file+":"+strings.Join(match[1:], "")] = site
		}
		match := imp.FindStringSubmatch(text)
		if match == nil {
			continue
		}
		names, module := match[1], match[2]
		if kind == pythonLanguage {
			module, names = names, module
		}
		candidates := kind.moduleCandidates(file, module)
		for _, piece := range strings.Split(strings.Trim(names, " ()"), ",") {
			fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(piece), "type "))
			if len(fields) > 0 {
				uses = append(uses, importUse{candidates, fields[0], site})
			}
		}
	}
	return uses
}

func (kind imports) moduleCandidates(file, module string) []string {
	if kind != pythonLanguage {
		module = path.Join(path.Dir(file), strings.TrimSuffix(module, ".js"))
		return []string{module, module + ".ts", module + ".tsx", path.Join(module, "index.ts"),
			path.Join(module, "index.tsx")}
	}
	base := ""
	if strings.HasPrefix(module, ".") {
		base = path.Dir(file)
		module = module[1:]
		for strings.HasPrefix(module, ".") {
			base = path.Dir(base)
			module = module[1:]
		}
	}
	module = path.Join(base, strings.ReplaceAll(module, ".", "/"))
	return []string{module + ".py", path.Join(module, "__init__.py")}
}
