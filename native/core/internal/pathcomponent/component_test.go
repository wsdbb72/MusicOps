package pathcomponent

import "testing"

func TestValidateComponentRejectsWindowsUnsafeNames(t *testing.T) {
	for _, valid := range []string{"Artist", "群星", "A.B", "CONcert"} {
		if err := ValidateComponent(valid); err != nil {
			t.Fatalf("ValidateComponent(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"", ".", "..", "CON", "con.txt", "NUL", "COM1", "LPT9", "AC:DC", "a/b", "a\\b", "a?b", "tail.", "tail ", "bad\x01"} {
		if err := ValidateComponent(invalid); err == nil {
			t.Fatalf("ValidateComponent(%q) accepted unsafe component", invalid)
		}
	}
}
