package lang

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		files      map[string]string
		definition string
	}{
		{"python", map[string]string{"pkg/api.py": "value()\nclass Service: pass\n", "pkg/client.py": "from .api import value, Service as App\nfrom elsewhere import Service\n"}, "pkg/api.py"},
		{"typescript", map[string]string{"api/index.ts": "export class Service {}\nconst local = 0;\n", "ui/client.ts": "import {Service as App,local} from '../api';\nimport {Service} from 'external';\n"}, "api/index.ts"},
		{"go", map[string]string{"go.mod": "module example.local/test\n\ngo 1.25.0\n", "api.go": "package test\ntype Service struct{}\nvar value = 1\n", "client.go": "package test\nfunc Run() { value := 3; _ = value; _ = Service{} }\n"}, "api.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var names []string
			for p, body := range tc.files {
				abs := filepath.Join(dir, p)
				if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(abs, []byte(body), 0644); err != nil {
					t.Fatal(err)
				}
				names = append(names, p)
			}
			refs, err := Analyzer(tc.name).References(t.Context(), dir, names)
			if err != nil {
				t.Fatal(err)
			}
			var count int
			for _, ref := range refs {
				if ref.Definition.Path == tc.definition && ref.Use.Path != tc.definition {
					count++
					if ref.Symbol != "Service" {
						t.Fatal("spurious symbol", ref)
					}
				}
			}
			if count != 1 {
				t.Fatal(refs)
			}
		})
	}
}
