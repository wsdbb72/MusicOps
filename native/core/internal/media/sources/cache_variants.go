package sources

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func variantCacheKey(resource, variant string) string {
	return filepath.Join(cacheKey("variants "+resource), "v-"+url.QueryEscape(variant))
}

// GetJSONVariant 把同一实体的不同字段组合存在同一目录，响应体只写一份，沿用原有过期和清理规则。
func (r *Requester) GetJSONVariant(ctx context.Context, address, resource, variant string, cached func(time.Time, []byte) bool, decode func([]byte) (bool, bool)) error {
	_, err := r.getJSON(ctx, address, &jsonVariant{key: variantCacheKey(resource, variant), use: cached}, nil, "", decode)
	return err
}

type jsonVariant struct {
	key string
	use func(time.Time, []byte) bool
}

// UseCachedJSONVariant 取该实体最新的可用响应，旧缓存按字段组合对应的原请求地址定位。
// 200 由调用者核对字段，404 对整个实体有效。两者都沿用各自的过期时间。
func (r *Requester) UseCachedJSONVariant(ctx context.Context, resource string, legacy map[string]string, use func(string, []byte) bool) (time.Time, error) {
	if err := CheckPermit(ctx); err != nil || r.cache.dir == "" {
		return time.Time{}, err
	}
	var fetched time.Time
	var result error
	consider := func(key, fields string) {
		cached, hit, _ := r.cache.lookup(ctx, key, false, true)
		if !hit || !cached.StoredAt.After(fetched) {
			return
		}
		switch {
		case cached.Status == http.StatusNotFound:
			result = ErrNotFound
		case cached.Status == http.StatusOK && int64(len(cached.Body)) <= jsonLimit(ctx) && use(fields, []byte(cached.Body)):
			result = nil
		default:
			return
		}
		fetched = cached.StoredAt
	}
	scope := cacheKey("variants " + resource)
	entries, err := os.ReadDir(filepath.Join(r.cache.dir, scope[:2], scope))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.cache.warning(ctx)
	}
	for _, item := range entries {
		if err := ctx.Err(); err != nil {
			return time.Time{}, err
		}
		name, ok := strings.CutSuffix(item.Name(), ".json")
		fields, variantEntry := strings.CutPrefix(name, "v-")
		variant, err := url.QueryUnescape(fields)
		if ok && variantEntry && err == nil {
			consider(filepath.Join(scope, name), variant)
		}
	}
	for fields, address := range legacy {
		if err := ctx.Err(); err != nil {
			return time.Time{}, err
		}
		consider(cacheKey("GET "+address), fields)
	}
	if !fetched.IsZero() {
		r.hit(ctx)
	}
	return fetched, result
}
