package smoke

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 这些检查守住发布脚本/容器入口的高风险写法：workflow 输入不得直接拼进 shell，
// entrypoint 不得用可预测临时名写首次密码。
func TestReleaseWorkflowsDoNotInterpolateVersionIntoShell(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	for _, rel := range []string{
		filepath.Join(".github", "workflows", "macos-release.yml"),
		filepath.Join(".github", "workflows", "docker-release.yml"),
	} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, forbidden := range []string{
			`VERSION="${{ inputs.version }}"`,
			`--tag ${{ inputs.version }}`,
			`--version ${{ inputs.version }}`,
		} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s still interpolates inputs.version into shell: %s", rel, forbidden)
			}
		}
		if !strings.Contains(text, "VERSION_INPUT") && !strings.Contains(text, "RELEASE_VERSION") {
			t.Fatalf("%s does not pass version through env", rel)
		}
		if !strings.Contains(text, `^[0-9]+\.[0-9]+\.[0-9]+$`) {
			t.Fatalf("%s does not validate version format", rel)
		}
	}
}

func TestEntrypointUsesMktempForPasswordFile(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "docker", "entrypoint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, `.tmp.$$`) {
		t.Fatal("entrypoint still uses predictable temporary password path")
	}
	if !strings.Contains(text, `mktemp "${PASSWORD_FILE}.XXXXXX"`) {
		t.Fatal("entrypoint does not use mktemp")
	}
	if !strings.Contains(text, `-L "$PASSWORD_FILE"`) || !strings.Contains(text, `-L "$tmp"`) {
		t.Fatal("entrypoint does not reject symlink password paths")
	}
}

func TestWindowsBuildScriptManifestUsesPosixSeparators(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "packaging", "build_windows_go.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `.Replace('\','/')`) {
		t.Fatal("build_windows_go.ps1 does not normalize Windows manifest paths with a single backslash")
	}
	if strings.Contains(text, `.Replace('\\','/')`) {
		t.Fatal("build_windows_go.ps1 still has the PowerShell double-backslash typo")
	}
	if !strings.Contains(text, "Manifest path contains a backslash") {
		t.Fatal("build_windows_go.ps1 does not assert the manifest contains no backslash")
	}
}
