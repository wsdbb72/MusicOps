package i18n

import (
	"context"
	"encoding/json"
	"testing"
)

func Test解析语言只接受精确的英文代码(t *testing.T) {
	for _, test := range []struct {
		input string
		want  Locale
	}{
		{"en", En},
		{"zh-CN", ZhCN},
		{"", ZhCN},
		{"fr", ZhCN},
		{"EN", ZhCN},
		{"en-US", ZhCN},
		{" en ", ZhCN},
	} {
		if got := Parse(test.input); got != test.want {
			t.Errorf("Parse(%q) = %q，期望 %q", test.input, got, test.want)
		}
	}
}

func Test英文文字为空时使用中文(t *testing.T) {
	if got := T("不存在", "").In(En); got != "不存在" {
		t.Fatalf("英文为空时得到 %q，期望中文原文", got)
	}
}

func Test双语模板使用同一组参数(t *testing.T) {
	got := Tf("%s 有 %d 首曲目", "%s has %d tracks", "Sample Album", 3)
	want := Text{Zh: "Sample Album 有 3 首曲目", En: "Sample Album has 3 tracks"}
	if got != want {
		t.Fatalf("格式化结果 = %+v，期望 %+v", got, want)
	}
}

func Test读取双语对象和旧字符串(t *testing.T) {
	for _, test := range []struct {
		name  string
		input string
		want  Stored
	}{
		{"双语对象", `{"zh-CN":"扫描完成","en":"Scan completed"}`, Stored{Zh: "扫描完成", En: "Scan completed"}},
		{"旧字符串", `"扫描完成"`, Stored{Zh: "扫描完成"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var got Stored
			if err := json.Unmarshal([]byte(test.input), &got); err != nil {
				t.Fatalf("解析存库文字失败：%v", err)
			}
			if got != test.want {
				t.Fatalf("存库文字 = %+v，期望 %+v", got, test.want)
			}
		})
	}
}

func Test上下文未设置语言时使用中文(t *testing.T) {
	if got := FromContext(context.Background()); got != ZhCN {
		t.Fatalf("默认语言 = %q，期望 %q", got, ZhCN)
	}
}
