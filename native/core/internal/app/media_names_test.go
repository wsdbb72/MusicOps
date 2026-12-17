package app

import "testing"

func TestMediaNamesNearbyAndPatch(t *testing.T) {
	application := newApp(t)
	body := post(t, application, "/v1/media/names/nearby", map[string]any{"a": "枝行谱", "b": "枝航谱"})
	if body["ok"] != true || body["nearby"] != true {
		t.Fatalf("unexpected nearby response: %v", body)
	}
	// 繁体与简体是等价写法，不算错字，但修正会采用本地拼写。
	body = post(t, application, "/v1/media/names/nearby", map[string]any{"a": "周杰伦", "b": "周杰倫"})
	if body["nearby"] != false {
		t.Fatalf("equivalent names should not be nearby: %v", body)
	}
	body = post(t, application, "/v1/media/names/patch", map[string]any{"local": "周杰伦", "external": "周杰倫"})
	if body["ok"] != true || body["patched"] != "周杰伦" {
		t.Fatalf("unexpected patch response: %v", body)
	}
}
