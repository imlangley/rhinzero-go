package commands

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// bannedCopy lists English words that have one agreed Indonesian form in bot
// text: tautan, stiker, grup, pesan suara, perintah, unduh, balas.
var bannedCopy = regexp.MustCompile(`(?i)(^|[^\w./<>=-])(links?|stickers?|groups?|voice notes?|commands?|downloads?|downloaded|di-?download|reply|di-?reply)(-?nya)?([^\w./<>=:-]|$)`)

// notUserText: transcript markers for the model, .group subcommands, log scopes
// and moderation reasons.
var notUserText = regexp.MustCompile(`VOICE NOTE|^group (linkgc|open|close)|^(img2prompt|whatmusic|transcribe) reply$|^baby |^group link$|^WhatsApp invite link$|^external link$`)

// hintStyle: one shape for every complete help message. Product names keep their
// capital; a message that ends in an example or a URL needs no period.
var hintStyle = regexp.MustCompile(`(?s)^$|^([^A-Z]|WhatsApp|AI |QR|PDF|NSFW).*([.!?]|(contoh|https?:).*)$`)

// TestUserTextUsesAgreedWords reads every sentence in the bot's source. Log,
// error-wrapping and pattern strings are not shown to users and are skipped.
func TestUserTextUsesAgreedWords(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"../groups", "../app", "../dispatch"} {
		more, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, more...)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		tree, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ImportSpec:
				return false
			case *ast.CallExpr:
				return !isInternalText(n)
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && key.Name == "Message" {
					if lit, ok := n.Value.(*ast.BasicLit); ok {
						if text, err := strconv.Unquote(lit.Value); err == nil && !hintStyle.MatchString(text) {
							t.Errorf("%s: hint %q must start in lower case and end with punctuation", fset.Position(lit.Pos()), text)
						}
					}
				}
			case *ast.BasicLit:
				if n.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(n.Value)
				if err != nil || !strings.Contains(text, " ") {
					return true
				}
				if m := bannedCopy.FindString(text); m != "" && !notUserText.MatchString(text) {
					t.Errorf("%s: %q uses %q", fset.Position(n.Pos()), text, strings.TrimSpace(m))
				}
			}
			return true
		})
	}
}

// isInternalText reports calls whose strings never reach a user.
func isInternalText(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "Errorf", "New", "MustCompile", "Debug", "Info", "Warn", "Error", "WarnContext", "ErrorContext", "Exec", "Query", "QueryRow":
		return true
	}
	return false
}
