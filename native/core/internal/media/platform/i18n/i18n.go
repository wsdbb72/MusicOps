// Package i18n 提供请求语言、双语文字和存库格式。
package i18n

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

// Locale 是界面语言；后端只认简体中文和英文。
type Locale string

// ZhCN 与 En 是支持的两种语言；没带或不认识的一律按简体中文。
const (
	ZhCN Locale = "zh-CN"
	En   Locale = "en"
)

// Parse 把请求头或数据库里的取值转成 Locale，不认识的值返回 ZhCN。
func Parse(value string) Locale {
	if value == string(En) {
		return En
	}
	return ZhCN
}

type localeKey struct{}

// WithLocale 把请求语言放进 context。
func WithLocale(ctx context.Context, locale Locale) context.Context {
	return context.WithValue(ctx, localeKey{}, locale)
}

// FromContext 读出请求语言，没有时返回 ZhCN。
func FromContext(ctx context.Context) Locale {
	locale, _ := ctx.Value(localeKey{}).(Locale)
	return Parse(string(locale))
}

// Text 是给用户看的双语文字；JSON 形如 {"zh-CN":"…","en":"…"}。
type Text struct {
	Zh string `json:"zh-CN"`
	En string `json:"en"`
}

// T 构造双语文字。
func T(zh, en string) Text {
	return Text{Zh: zh, En: en}
}

// Tf 用同一组参数分别格式化中英文模板。
func Tf(zhFormat, enFormat string, args ...any) Text {
	return T(fmt.Sprintf(zhFormat, args...), fmt.Sprintf(enFormat, args...))
}

// In 取指定语言的文字，英文为空时退回中文，让 Stored 读取的旧记录按原文显示。
func (text Text) In(locale Locale) string {
	if locale == En && text.En != "" {
		return text.En
	}
	return text.Zh
}

// Error 携带可显示的双语报错，并保留原错误链。
type Error struct {
	Text
	cause error
}

// NewError 构造带双语文字的错误。
func NewError(text Text) *Error { return &Error{Text: text} }

// WrapError 给现有错误附加可显示的双语文字。
func WrapError(text Text, cause error) *Error {
	return &Error{Text: text, cause: cause}
}

func (err *Error) Error() string { return err.Zh }
func (err *Error) Unwrap() error { return err.cause }

// Stored 在数据库中保存双语文字，同时读取旧记录的纯字符串。
type Stored Text

func (stored *Stored) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	var text Text
	var err error
	if len(data) > 0 && data[0] == '"' {
		err = json.Unmarshal(data, &text.Zh)
	} else {
		err = json.Unmarshal(data, &text)
	}
	if err == nil {
		*stored = Stored(text)
	}
	return err
}

// In 取指定语言的文字。
func (stored Stored) In(locale Locale) string {
	return Text(stored).In(locale)
}
