package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every setting the code reads is documented in .env.example, and the template
// lists nothing the code ignores.
func TestEnvExampleMatchesTheCode(t *testing.T) {
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^#? ?([A-Z][A-Z0-9_]+)=`).FindAllStringSubmatch(string(raw), -1) {
		listed[m[1]] = true
	}
	read, named := map[string]bool{}, map[string]bool{}
	reads := regexp.MustCompile(`(?:Getenv|LookupEnv|\bg[a-zA-Z]*)\("([A-Z][A-Z0-9_]+)"`)
	names := regexp.MustCompile(`"([A-Z][A-Z0-9_]+)"`)
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || d.Name() == "env_settings.go" {
				return err
			}
			src, err := os.ReadFile(path)
			for _, m := range reads.FindAllStringSubmatch(string(src), -1) {
				read[m[1]] = true
			}
			for _, m := range names.FindAllStringSubmatch(string(src), -1) {
				named[m[1]] = true
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	delete(read, "TERMAI_API_KEY") // old names, in the comment above XTERM_API_KEY
	delete(read, "TERMAI_API_URL")
	for key := range read {
		if !listed[key] {
			t.Errorf("%s is read by the code but missing from .env.example", key)
		}
	}
	for key := range listed {
		if !named[key] {
			t.Errorf("%s is in .env.example but nothing reads it", key)
		}
	}
}

func TestPanelListsEverySettingAndHidesSecrets(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^#? ?([A-Z][A-Z0-9_]+)=`).FindAllStringSubmatch(string(raw), -1) {
		listed[m[1]] = true
	}
	secret := regexp.MustCompile(`KEY|PASSWORD|TOKEN$|SECRET|NUMBER|PROXY|USERS`)
	for _, s := range DescribeEnv(func(string) (string, bool) { return "nilai", true }) {
		if !listed[s.Name] {
			t.Errorf("%s is not in .env.example", s.Name)
		}
		delete(listed, s.Name)
		if !s.Set || s.Hidden != (s.Value == "") || (secret.MatchString(s.Name) && !s.Hidden) {
			t.Errorf("%s = %+v", s.Name, s)
		}
	}
	for name := range listed {
		t.Errorf("%s is missing from the panel list", name)
	}
}
