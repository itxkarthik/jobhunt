package dedup

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itxkarthik/jobhunt/internal/model"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"Razorpay Software Pvt Ltd": "razorpay",
		"Acme Technologies, Inc.":   "acme",
		"Stripe":                    "stripe",
		"PhonePe (India)":           "phonepe",
	} {
		if got := NormCompany(in); got != want {
			t.Errorf("NormCompany(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"Sr. Backend Engineer (Remote)":   "senior back end engineer",
		"SWE Intern [2027]":               "software engineer intern",
		"Software Engineering Internship": "software engineering intern",
	} {
		if got := NormTitle(in); got != want {
			t.Errorf("NormTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMerge(t *testing.T) {
	salary := 400000.0
	now := time.Now()
	jobs := []model.Job{
		{ID: "greenhouse:1", Source: "greenhouse", Company: "Razorpay", Title: "Backend Engineer Intern", City: "Bengaluru", Countries: []string{"IN"}, PostedAt: now.Add(-24 * time.Hour), Description: "short"},
		{ID: "himalayas:1", Source: "himalayas", Company: "Razorpay Software Pvt Ltd", Title: "Backend Engineer Intern (Remote)", Countries: []string{"IN"}, PostedAt: now, Description: "a much longer description with lots of detail", SalaryMax: &salary, Currency: "INR"},
		{ID: "greenhouse:2", Source: "greenhouse", Company: "Razorpay", Title: "Frontend Engineer Intern", City: "Bengaluru", Countries: []string{"IN"}},
		{ID: "lever:9", Source: "lever", Company: "Razorpay", Title: "Backend Engineer Intern", City: "Pune", Countries: []string{"IN"}}, // different city
		{ID: "hn:5", Source: "hn", Company: "Other Co", Title: "Backend Engineer Intern", City: "Bengaluru", Countries: []string{"IN"}},
	}
	got := Merge(jobs, nil)
	if len(got) != 4 {
		t.Fatalf("got %d jobs, want 4: %+v", len(got), got)
	}
	m := got[0]
	if !slices.Equal(m.Sources, []string{"greenhouse", "himalayas"}) {
		t.Errorf("sources = %v", m.Sources)
	}
	if m.ID != "himalayas:1" || m.SalaryMax == nil {
		t.Errorf("should keep the richer record, got %s", m.ID)
	}
	if !m.PostedAt.Equal(now.Add(-24 * time.Hour)) {
		t.Errorf("should keep the earliest posting date, got %v", m.PostedAt)
	}
	if m.Key == "" || m.Key != Key(&jobs[0]) {
		t.Errorf("key = %q, want first-seen key %q", m.Key, Key(&jobs[0]))
	}
}

func TestKeyStable(t *testing.T) {
	a := model.Job{Company: "Stripe, Inc.", Title: "Software Engineer, Intern", Countries: []string{"IN"}, City: "Bengaluru"}
	b := model.Job{Company: "stripe", Title: "Software Engineer Intern", Countries: []string{"IN"}, City: "bengaluru"}
	if Key(&a) != Key(&b) {
		t.Error("equivalent postings should share a key")
	}
}

func TestMergeByURL(t *testing.T) {
	jobs := []model.Job{
		{Source: "greenhouse", Company: "Fam", Title: "Backend Engineer Intern", URL: "https://job-boards.greenhouse.io/fam/jobs/1"},
		{Source: "linkedin", Company: "FamPay", Title: "Backend Engineering Intern", URL: "https://boards.greenhouse.io/fam/jobs/1/?utm_source=linkedin&gh_src=x#apply"},
		// Two listings from one source on the same careers page are two
		// jobs, and so are other sources' jobs linking to it.
		{Source: "hn", Company: "Acme", Title: "Go Developer", URL: "https://acme.example/careers/open"},
		{Source: "hn", Company: "Acme", Title: "Designer", URL: "https://acme.example/careers/open"},
		{Source: "wwr", Company: "Acme", Title: "Data Engineer", URL: "https://acme.example/careers/open"},
		{Source: "remoteok", Company: "Acme", Title: "Product Manager", URL: "https://acme.example/careers/open/"},
		// A one-segment path doesn't name a posting.
		{Source: "a", Company: "Beta", Title: "Data Engineer", URL: "https://beta.example/careers"},
		{Source: "b", Company: "Beta", Title: "Data Analyst", URL: "https://beta.example/careers"},
	}
	got := Merge(jobs, nil)
	if len(got) != 7 || !slices.Equal(got[0].Sources, []string{"greenhouse", "linkedin"}) {
		t.Fatalf("got %d jobs, first from %v", len(got), got[0].Sources)
	}
	if postingURL("https://news.ycombinator.com/item?id=1") == postingURL("https://news.ycombinator.com/item?id=2") {
		t.Error("query parameters that name the posting must be kept")
	}
}

// Two postings at one company, from two sources unless sameSource, merge
// when their titles differ only in word forms, or when their titles are
// contained in the other and their descriptions are the same text that no
// third posting (template) shares.
func TestMergePairs(t *testing.T) {
	words := func(prefix string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "%s%d ", prefix, i)
		}
		return b.String()
	}
	blurb := words("about", 90) // the company paragraph every posting has
	posting := blurb + words("role", 200)
	for _, tc := range []struct {
		a, b, third  string // third: another posting from a's source, with descA
		descA, descB string
		sameSource   bool
		expB         model.Experience // b's classified experience; a's is empty
		want         bool
	}{
		{a: "Backend Engineer Intern", b: "Backend Engineering Intern", want: true},
		{a: "Software Developer Intern", b: "Software Development Intern", want: true},
		{a: "SDE 1", b: "Software Engineer I", want: true},
		{a: "Intern - Backend", b: "Backend Intern", want: true},
		{a: "SDE 1", b: "SDE 2"},
		{a: "Backend Engineer Intern", b: "Frontend Engineer Intern"},
		{a: "Platform Engineer", b: "Backend Platform Engineer", descA: posting, descB: posting, want: true},
		{a: "Platform Engineer", third: "Platform Engineer, Payments", b: "Backend Platform Engineer", descA: posting, descB: posting},
		{a: "Platform Engineer", b: "Backend Platform Engineer", descA: posting, descB: posting, sameSource: true},
		{a: "Platform Engineer", b: "Backend Platform Engineer", descA: posting, descB: blurb + words("other", 200)},
		{a: "Platform Engineer", b: "Backend Platform Engineer", descA: blurb, descB: blurb},
		{a: "Software Engineer, Payments", third: "Software Engineer, Risk", b: "Software Engineer, Lending", descA: posting, descB: posting},
		{a: "Software Engineer 1, Platform", b: "Software Engineer 2, Platform", descA: posting, descB: posting},
		{a: "Software Engineer", b: "Senior Software Engineer", descA: posting, descB: posting, expB: model.ExpSenior},
	} {
		src := map[bool]string{false: "lever", true: "greenhouse"}[tc.sameSource]
		jobs := []model.Job{{Source: "greenhouse", Company: "Acme", Title: tc.a, Countries: []string{"IN"}, Description: tc.descA}}
		if tc.third != "" {
			jobs = append(jobs, model.Job{Source: "greenhouse", Company: "Acme", Title: tc.third, Countries: []string{"IN"}, Description: tc.descA})
		}
		jobs = append(jobs, model.Job{Source: src, Company: "Acme", Title: tc.b, Countries: []string{"IN"}, Description: tc.descB, Experience: tc.expB})
		rev := slices.Clone(jobs)
		slices.Reverse(rev) // input order must not change the result
		for _, in := range [][]model.Job{jobs, rev} {
			if merged := len(Merge(in, nil)) < len(in); merged != tc.want {
				t.Errorf("%q + %q (same source %v): merged = %v, want %v", tc.a, tc.b, tc.sameSource, merged, tc.want)
			}
		}
	}
	// all: a third posting a filter dropped still marks the text as a
	// template; a dropped copy of one of the pair doesn't.
	mk := func(src, title string) model.Job {
		return model.Job{Source: src, Company: "Acme", Title: title, Countries: []string{"IN"}, Description: posting}
	}
	pair := []model.Job{mk("greenhouse", "Platform Engineer"), mk("lever", "Backend Platform Engineer")}
	if got := Merge(pair, append(slices.Clone(pair), mk("greenhouse", "Platform Engineer, Payments"))); len(got) != 2 {
		t.Error("a filtered-out third posting with the same text must keep the pair apart")
	}
	if got := Merge(pair, append(slices.Clone(pair), mk("himalayas", "Platform Engineer"))); len(got) != 1 {
		t.Error("a filtered-out copy of the pair must not keep it apart")
	}
	renamed := mk("himalayas", "Platform Engineer") // same link, richer, so its spelling is kept
	renamed.Company, renamed.City, renamed.URL, pair[0].URL = "Acme AI", "Pune", "https://x.example/jobs/1", "https://x.example/jobs/1"
	three := append(slices.Clone(pair), renamed, mk("greenhouse", "Platform Engineer, Payments"))
	if got := Merge(three, nil); len(got) != 3 {
		t.Errorf("a kept company spelling must not hide the template: %d jobs, want 3", len(got))
	}
	if !slices.Contains(titleSet("Business Development Intern"), "development") {
		t.Error(`"business development" must stay itself, not "developer"`)
	}
}
