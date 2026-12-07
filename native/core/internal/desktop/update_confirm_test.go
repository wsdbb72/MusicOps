package desktop

import "testing"

func TestIsUpdateInstallConfirmed(t *testing.T) {
	for _, ans := range []string{"下载并安装", "Yes", "yes", "YES", "是", "Ok", "OK", "  Yes  "} {
		if !isUpdateInstallConfirmed(ans) {
			t.Fatalf("expected %q to be confirmed", ans)
		}
	}
	for _, ans := range []string{"", "稍后", "No", "no", "Cancel", "否"} {
		if isUpdateInstallConfirmed(ans) {
			t.Fatalf("expected %q to NOT be confirmed", ans)
		}
	}
}
