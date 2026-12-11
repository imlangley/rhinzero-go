package pel

import (
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/ai"
)

// normalizeStoredRoleReference is the pre-fastpath implementation, kept here
// only as an equivalence oracle for the canonical-role fastpath.
func normalizeStoredRoleReference(role string) ai.Role {
	switch ai.Role(strings.ToLower(strings.TrimSpace(role))) {
	case ai.RoleSystem:
		return ai.RoleSystem
	case ai.RoleAssistant, "model":
		return ai.RoleAssistant
	case ai.RoleTool:
		return ai.RoleTool
	default:
		return ai.RoleUser
	}
}

func TestNormalizeStoredRoleMatchesReference(t *testing.T) {
	cases := []string{
		// canonical stored values (fastpath)
		"system", "user", "assistant", "model", "tool",
		// mixed/upper case (fallback)
		"SYSTEM", "System", "sYsTeM", "USER", "User", "ASSISTANT", "Assistant",
		"MODEL", "Model", "TOOL", "Tool",
		// surrounding whitespace, ASCII and Unicode
		" system ", "\tsystem\n", "\u00a0system\u00a0", "\u2003tool\u2003",
		" assistant ", " model ", " USER ", "\r\ntool\r\n",
		// unknown / empty / near-miss
		"", " ", "unknown", "admin", "root", "function", "developer",
		"system1", "1system", "systems", "assistants", "models", "userx",
		"sys tem", "mo del", "to ol", "\x00system", "system\x00",
		"\xff\xfe", "s\xffstem", "syst\xc3\xa9m", // invalid UTF-8 / accented
		// fullwidth / non-ASCII lookalikes (must NOT become canonical)
		"ｓｙｓｔｅｍ", "ｕｓｅｒ", "ａｓｓｉｓｔａｎｔ",
		// Turkish dotted capital I lowercases outside the canonical set
		"SYSTEMİ", "ASSİSTANT",
	}
	for _, role := range cases {
		if got, want := normalizeStoredRole(role), normalizeStoredRoleReference(role); got != want {
			t.Errorf("normalizeStoredRole(%q) = %q, want %q", role, got, want)
		}
	}
}
