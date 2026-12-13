package lang

import (
	"context"
	"os"
	"path"
	"regexp"
	"strings"

	"undoanything/internal/domain"
)

type imports string

var tsDecl = regexp.MustCompile(`^export\s+(?:declare\s+)?(?:async\s+)?(?:const|let|var|enum|interface|type|class|function)\s+([\w$]+)`)
var tsImport = regexp.MustCompile(`^\s*import\s+(?:type\s+)?\{([^}]+)\}\s*from\s*['"](\.[^'"]+)['"]`)
var pyDecl = regexp.MustCompile(`^(?:(?:(?:async\s+)?def|class)\s+([A-Za-z_]\w*)\s*[:(]|([A-Za-z_]\w*)\s*(?::[^=]+)?=[^=])`)
var pyImport = regexp.MustCompile(`^\s*from\s+([.\w]+)\s+import\s+([^#]+)`)

func (kind imports) References(ctx context.Context, dir string, paths []string) ([]domain.Reference, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	defs := map[string]domain.Location{}
	type use struct {
		modules []string
		name    string
		site    domain.Location
	}
	var uses []use
	decl, imp := tsDecl, tsImport
	if kind == "python" {
		decl, imp = pyDecl, pyImport
	}
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ext := path.Ext(p)
		if kind == "python" && ext != ".py" || kind == "typescript" && ext != ".ts" && ext != ".tsx" {
			continue
		}
		data, err := root.ReadFile(p)
		if err != nil {
			return nil, err
		}
		for line, text := range strings.Split(string(data), "\n") {
			site := domain.Location{Path: p, Line: line}
			if m := decl.FindStringSubmatch(text); m != nil {
				defs[p+":"+strings.Join(m[1:], "")] = site
			}
			m := imp.FindStringSubmatch(text)
			if m == nil {
				continue
			}
			names, module := m[1], m[2]
			var candidates []string
			if kind == "python" {
				module, names = m[1], m[2]
				base := ""
				if strings.HasPrefix(module, ".") {
					base = path.Dir(p)
					module = module[1:]
					for strings.HasPrefix(module, ".") {
						base = path.Dir(base)
						module = module[1:]
					}
				}
				module = path.Join(base, strings.ReplaceAll(module, ".", "/"))
				candidates = []string{module + ".py", path.Join(module, "__init__.py")}
			} else {
				module = path.Join(path.Dir(p), strings.TrimSuffix(module, ".js"))
				candidates = []string{module, module + ".ts", module + ".tsx", path.Join(module, "index.ts"), path.Join(module, "index.tsx")}
			}
			for _, piece := range strings.Split(strings.Trim(names, " ()"), ",") {
				fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(piece), "type "))
				if len(fields) > 0 {
					uses = append(uses, use{candidates, fields[0], site})
				}
			}
		}
	}
	var refs []domain.Reference
	for _, u := range uses {
		for _, module := range u.modules {
			if def, ok := defs[module+":"+u.name]; ok {
				refs = append(refs, domain.Reference{Definition: def, Use: u.site, Symbol: u.name})
				break
			}
		}
	}
	return refs, nil
}
