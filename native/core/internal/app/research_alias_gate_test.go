package app

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/searchdecision"
)

func TestResearchAliasPopulatesReportForWorkflowGate(t *testing.T) {
	sites := make([]searchdecision.SiteReport, 0, len(searchdecision.TrackerSites))
	for _, s := range searchdecision.TrackerSites {
		sites = append(sites, searchdecision.SiteReport{
			Site:          s,
			Status:        "OK",
			Attempted:     true,
			ExpectedTitle: "Ego",
		})
	}
	report := searchdecision.Report{
		Scene:             "upgrade",
		IdentityConfirmed: true,
		Query:             "Charlie Puth Ego",
		Sites:             sites,
	}
	// 原报告未填 AI 字段时，Decide 不会返回 ActionResearch
	orig, err := searchdecision.Decide(report)
	if err != nil {
		t.Fatalf("orig decide failed: %v", err)
	}
	if orig.Action == searchdecision.ActionResearch {
		t.Fatalf("unexpected ActionResearch without AI fields: %+v", orig)
	}
	// 同步写入 AI 别名后，Decide 合法返回 ActionResearch，与 gateSearch 100% 一致
	candidateReport := report
	candidateReport.AIEnabled = true
	candidateReport.AIGrounded = true
	candidateReport.AIProposedQuery = "Charlie Puth - Ego (Single)"
	redecided, err := searchdecision.Decide(candidateReport)
	if err != nil {
		t.Fatalf("redecide failed: %v", err)
	}
	if redecided.Action != searchdecision.ActionResearch {
		t.Fatalf("expected ActionResearch, got %+v", redecided)
	}
	// 存在候选 mismatch 时 Decide 保持 ActionReviewCandidate，不会强行切 ActionResearch 撞碎 gateSearch
	mismatchReport := candidateReport
	mismatchReport.Sites = append([]searchdecision.SiteReport(nil), candidateReport.Sites...)
	mismatchReport.Sites[0].CandidateCount = 1
	mismatchReport.Sites[0].ObservedTitle = "Other Album"
	mm, err := searchdecision.Decide(mismatchReport)
	if err != nil {
		t.Fatalf("mismatch decide failed: %v", err)
	}
	if mm.Action == searchdecision.ActionResearch {
		t.Fatalf("mismatch report must not force ActionResearch: %+v", mm)
	}
}
