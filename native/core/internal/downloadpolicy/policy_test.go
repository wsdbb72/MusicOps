package downloadpolicy

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/dataengine"
	"github.com/wsdbb72/MusicOps/native/core/internal/searchdecision"
)

func names(steps []Step) []string {
	out := make([]string, len(steps))
	for i, step := range steps {
		out[i] = step.Name
	}
	return out
}

func equal(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestDefaultOrderPrefersLosslessSubscriptions(t *testing.T) {
	bare, err := Plan(DefaultSources(), Track{})
	if err != nil || !equal(names(bare), []string{"applemusic", "tidal", "qqmusic", "netease", "migu", "qianqian", "joox", "playlist"}) {
		t.Fatal(names(bare), err)
	}
	known, err := Plan(DefaultSources(), Track{SourceKnown: true})
	if err != nil || !equal(names(known), []string{"applemusic", "tidal", "qqmusic", "netease", "migu", "qianqian", "joox"}) {
		t.Fatal(names(known), err)
	}
	info, err := Plan(DefaultSources(), Track{InfoKnown: true, PlaylistPlatform: "qqmusic"})
	if err != nil || !equal(names(info), []string{"applemusic", "tidal", "qqmusic", "netease", "migu", "qianqian", "joox"}) {
		t.Fatal(names(info), err)
	}
	labeled, err := Plan(DefaultSources(), Track{PlaylistPlatform: "qqmusic"})
	if err != nil || !equal(names(labeled), []string{"applemusic", "tidal", "qqmusic", "netease", "migu", "qianqian", "joox", "playlist:qqmusic"}) {
		t.Fatal(names(labeled), err)
	}
	if !equal(CanonicalOrder(), []string{"qobuz", "applemusic", "tidal", "deezer", "qqmusic", "netease", "migu", "qianqian", "joox", "playlist"}) {
		t.Fatal("canonical order", CanonicalOrder())
	}
	shuffled := DefaultSources()
	for i := range shuffled {
		if shuffled[i].Name == "qobuz" {
			shuffled[i].Enabled = true
		}
	}
	ordered, err := Plan(shuffled, Track{})
	if err != nil || !equal(names(ordered), []string{"qobuz", "applemusic", "tidal", "qqmusic", "netease", "migu", "qianqian", "joox", "playlist"}) {
		t.Fatal(names(ordered), err)
	}
	lossy := DefaultSources()
	lossy[4].Quality = "mp3"
	if _, err = Plan(lossy, Track{}); err == nil {
		t.Fatal("lossy switch accepted")
	}
}

func TestStreamingStaysClosedUntilTheTrackerMissIsSafe(t *testing.T) {
	sites := make([]searchdecision.SiteReport, 4)
	for i, site := range searchdecision.TrackerSites {
		sites[i] = searchdecision.SiteReport{Site: site, Status: "NO_RESOURCE", Attempted: true}
	}
	miss, err := searchdecision.Decide(searchdecision.Report{
		Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true, Sites: sites,
	})
	if err != nil || miss.Action != searchdecision.ActionFallback {
		t.Fatal(miss, err)
	}
	if !AllowStreaming(Gate{SearchAction: miss.Action, Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true}) {
		t.Fatal("safe miss")
	}
	sites[1].Status = "RATE_LIMITED"
	limited, err := searchdecision.Decide(searchdecision.Report{
		Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true, Sites: sites,
	})
	if err != nil || limited.Action != searchdecision.ActionRetry {
		t.Fatal(limited, err)
	}
	if AllowStreaming(Gate{SearchAction: limited.Action, Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true, DownloadClass: ClassRateLimited}) {
		t.Fatal("rate limit opened streaming")
	}
	for _, class := range []string{ClassMatch, ClassAuth, ClassAuthorization, ClassNetwork, ClassDownload, ClassImport} {
		if AllowStreaming(Gate{SearchAction: searchdecision.ActionFallback, Scene: "fill", IdentityConfirmed: true, StreamingEnabled: true, DownloadClass: class}) {
			t.Fatal(class)
		}
	}
	if AllowStreaming(Gate{SearchAction: searchdecision.ActionQueueRequest, Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true}) {
		t.Fatal("exact hit opened streaming")
	}
	if AllowStreaming(Gate{SearchAction: searchdecision.ActionFallback, Scene: "playlist", IdentityConfirmed: false, StreamingEnabled: true}) {
		t.Fatal("unknown identity")
	}
	if !AllowStreaming(Gate{Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true, DownloadClass: ClassTokenBudget, TokenRecorded: true}) {
		t.Fatal("recorded token exhaustion")
	}
	if AllowStreaming(Gate{Scene: "playlist", IdentityConfirmed: true, StreamingEnabled: true, DownloadClass: ClassTokenBudget}) {
		t.Fatal("unrecorded token exhaustion")
	}
}

func TestFixtureObservationIsNotADownload(t *testing.T) {
	plan, err := Plan(DefaultSources(), Track{PlaylistPlatform: "netease"})
	if err != nil {
		t.Fatal(err)
	}
	walk, err := Apply(plan, []Outcome{
		{Source: "applemusic", Class: ClassNoResult},
		{Source: "tidal", Class: ClassAuth},
		{Source: "qqmusic", Class: ClassFixture, Synthetic: true},
	}, 0)
	if err != nil || !walk.FixtureObserved || walk.Downloaded || walk.Imported || walk.ProductionVerified || walk.FailureClass != "" || len(walk.Next) != 0 {
		t.Fatal(walk, err)
	}
	if !equal(walk.Attempts, []string{"applemusic:no_result", "tidal:auth", "qqmusic:fixture_observed"}) {
		t.Fatal(walk.Attempts)
	}
	failed, err := Apply(plan, []Outcome{
		{Source: "applemusic", Class: ClassDownload},
		{Source: "tidal", Class: ClassNetwork},
		{Source: "qqmusic", Class: ClassAuthorization},
		{Source: "netease", Class: ClassImport},
	}, 0)
	if err != nil || failed.FailureClass != ClassImport || failed.FixtureObserved || failed.Downloaded || failed.Imported || len(failed.Next) != 0 {
		t.Fatal(failed, err)
	}
	if _, err = Apply(plan, []Outcome{{Source: "tidal", Class: ClassFixture}}, 0); err != dataengine.ErrInvalidRequest {
		t.Fatal(err)
	}
}

func TestTransientStreamingRetriesThenAsksForReview(t *testing.T) {
	plan, err := Plan(DefaultSources(), Track{SourceKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	outcomes := make([]Outcome, len(plan))
	for i, step := range plan {
		outcomes[i] = Outcome{Source: step.Name, Class: ClassNetwork}
	}
	first, err := Apply(plan, outcomes, 0)
	if err != nil || !first.Recoverable || first.RetryAfterSec != 600 || first.Downloaded || first.ReviewRequired || !equal(names(first.Next), names(plan)) {
		t.Fatal(first, err)
	}
	last, err := Apply(plan, outcomes, 3)
	if err != nil || last.Recoverable || !last.ReviewRequired || len(last.Next) != 0 || last.Downloaded || last.FailureClass != ClassNetwork {
		t.Fatal(last, err)
	}
}

func TestValidateOrderAndPlanOrdered(t *testing.T) {
	canonical := CanonicalOrder()
	if len(canonical) != 10 {
		t.Fatal(canonical)
	}
	if err := ValidateOrder(canonical); err != nil {
		t.Fatal(err)
	}
	reversed := make([]string, len(canonical))
	for i, name := range canonical {
		reversed[len(canonical)-1-i] = name
	}
	if err := ValidateOrder(reversed); err != nil {
		t.Fatal(err)
	}
	steps, err := PlanOrdered(DefaultSources(), reversed, Track{})
	if err != nil {
		t.Fatal(err)
	}
	// Only enabled sources produce steps (qobuz and deezer are off by
	// default), but the enabled steps follow the given order.
	if !equal(names(steps), []string{"playlist", "joox", "qianqian", "migu", "netease", "qqmusic", "tidal", "applemusic"}) {
		t.Fatal(names(steps), reversed)
	}
	// Plan with the canonical order is unchanged from before: only the
	// enabled sources produce steps, in canonical order.
	steps, err = Plan(DefaultSources(), Track{})
	if err != nil {
		t.Fatal(err)
	}
	if !equal(names(steps), []string{"applemusic", "tidal", "qqmusic", "netease", "migu", "qianqian", "joox", "playlist"}) {
		t.Fatal(names(steps), canonical)
	}
	short := canonical[:len(canonical)-1]
	duplicate := append([]string(nil), canonical...)
	duplicate[1] = duplicate[0]
	unknown := append([]string(nil), canonical...)
	unknown[len(unknown)-1] = "unknown"
	extra := append(append([]string(nil), canonical...), "tidal")
	for _, bad := range [][]string{short, duplicate, unknown, extra, nil} {
		if err := ValidateOrder(bad); err == nil {
			t.Fatalf("order %v must be rejected", bad)
		}
	}
}

func TestNormalizeOrderUpgradesLegacyOrderWithoutLosingPreference(t *testing.T) {
	legacy := []string{"netease", "qqmusic", "applemusic", "tidal", "qobuz", "deezer", "playlist"}
	got := NormalizeOrder(legacy)
	want := []string{"netease", "qqmusic", "applemusic", "tidal", "qobuz", "deezer", "migu", "qianqian", "joox", "playlist"}
	if !equal(got, want) {
		t.Fatalf("NormalizeOrder=%v want %v", got, want)
	}
	if err := ValidateOrder(got); err != nil {
		t.Fatal(err)
	}
}
