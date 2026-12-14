package desktop

import "strings"

func isUpdateInstallConfirmed(answer string) bool {
	trimmed := strings.TrimSpace(answer)
	return trimmed == "下载并安装" ||
		trimmed == "是" ||
		strings.EqualFold(trimmed, "Yes") ||
		strings.EqualFold(trimmed, "Ok")
}
