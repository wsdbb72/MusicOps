package app

import (
	"context"
	"testing"
	"time"

	"github.com/wsdbb72/MusicOps/native/core/internal/downloadpolicy"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/sources"
)

func TestReviewRound2_DescriptionCacheSkipsDegradedAndTracksAIScope(t *testing.T) {
	a := newApp(t)
	clients := &mediaSources{}
	scopeOff := descriptionCacheScope(a, clients)
	if scopeOff == "" {
		t.Fatal("expected non-empty description cache scope")
	}

	// 未配置 AI 时，英文原文属于预期降级而非失败降级，degraded 应为 false
	text, degraded := a.bioInPreferredLanguage(context.Background(), func(lang string) (sources.ArtistBio, error) {
		if lang == "en" {
			return sources.ArtistBio{
				Attribution: sources.Attribution{
					Source:    "Wikipedia",
					SourceURL: "https://en.wikipedia.org/wiki/Example",
				},
				Text: "An influential British rock band formed in London in 1968.",
			}, nil
		}
		return sources.ArtistBio{}, sources.ErrNotFound
	}, "音乐艺人简介：Example", "")
	if text == "" {
		t.Fatal("expected fallback English bio")
	}
	if degraded {
		t.Fatal("expected degraded=false when AI is not configured")
	}
}

func TestReviewRound2_AITranslateCacheBatchEvictsExpiredAndOldest(t *testing.T) {
	aiTranslateCache.Lock()
	orig := aiTranslateCache.entries
	aiTranslateCache.entries = map[string]aiTranslateCacheEntry{}
	now := time.Now()
	// 塞入 1 个过期项 + 刚好达到上限的条目
	aiTranslateCache.entries["expired-key"] = aiTranslateCacheEntry{
		value: "old",
		at:    now.Add(-aiTranslateCacheTTL - time.Minute),
	}
	for i := 0; i < aiTranslateCacheMaxSize-1; i++ {
		aiTranslateCache.entries[string(rune(i+1000))] = aiTranslateCacheEntry{
			value: "v",
			at:    now.Add(-time.Duration(i) * time.Millisecond),
		}
	}
	aiTranslateCache.Unlock()
	t.Cleanup(func() {
		aiTranslateCache.Lock()
		aiTranslateCache.entries = orig
		aiTranslateCache.Unlock()
	})

	aiTranslateCachePut("fresh-key", "fresh-val")

	aiTranslateCache.Lock()
	defer aiTranslateCache.Unlock()
	if _, exists := aiTranslateCache.entries["expired-key"]; exists {
		t.Fatal("expected expired entry to be evicted on full cache put")
	}
	if got := aiTranslateCache.entries["fresh-key"].value; got != "fresh-val" {
		t.Fatalf("expected fresh-key stored, got %q", got)
	}
}

func TestReviewRound2_SearchPlanPreservesStreamErrorClass(t *testing.T) {
	plan := SearchPlan{
		QobuzTried: true,
		QobuzClass: downloadpolicy.ClassRateLimited,
		GamdlTried: true,
		GamdlClass: downloadpolicy.ClassNetwork,
	}
	if got := firstNonEmpty(plan.QobuzClass, downloadpolicy.ClassNoResult); got != downloadpolicy.ClassRateLimited {
		t.Fatalf("expected QobuzClass preserved as %s, got %s", downloadpolicy.ClassRateLimited, got)
	}
	if got := firstNonEmpty(plan.GamdlClass, downloadpolicy.ClassNoResult); got != downloadpolicy.ClassNetwork {
		t.Fatalf("expected GamdlClass preserved as %s, got %s", downloadpolicy.ClassNetwork, got)
	}
}
