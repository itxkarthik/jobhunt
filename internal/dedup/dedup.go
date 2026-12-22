// Package dedup merges the same posting seen on several sources (a company's
// Greenhouse board, Himalayas, HN, …) into one record.
package dedup

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/itxkarthik/jobhunt/internal/classify"
	"github.com/itxkarthik/jobhunt/internal/model"
)

var (
	parenRe   = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)
	companyRe = regexp.MustCompile(`\b(inc|llc|ltd|limited|pvt|private|corp|corporation|co|gmbh|ag|bv|plc|technologies|technology|tech|software|solutions|labs|group|holdings|india|global)\b`)
)

var titleSynonyms = map[string]string{
	"sr": "senior", "jr": "junior", "swe": "software engineer", "sde": "software engineer",
	"eng": "engineer", "dev": "developer", "internship": "intern", "interns": "intern",
	"backend": "back end", "frontend": "front end", "fullstack": "full stack",
}

// NormCompany lowercases and strips legal suffixes: "Razorpay Software Pvt Ltd" -> "razorpay".
func NormCompany(s string) string {
	s = strings.ToLower(s)
	s = parenRe.ReplaceAllString(s, " ")
	s = companyRe.ReplaceAllString(strings.Join(classify.Tokenize(s), " "), " ")
	return strings.Join(strings.Fields(s), " ")
}

// NormTitle removes parentheticals ("(Remote)", "[2027]") and expands abbreviations.
func NormTitle(s string) string {
	s = parenRe.ReplaceAllString(strings.ToLower(s), " ")
	var out []string
	for _, t := range classify.Tokenize(s) {
		if syn, ok := titleSynonyms[t]; ok {
			out = append(out, strings.Fields(syn)...)
		} else {
			out = append(out, t)
		}
	}
	return strings.Join(out, " ")
}

// Key is a stable identity for a posting: company + title + primary country.
func Key(j *model.Job) string {
	country := ""
	if len(j.Countries) > 0 {
		country = j.Countries[0]
	}
	sum := sha256.Sum256([]byte(NormCompany(j.Company) + "|" + NormTitle(j.Title) + "|" + country + "|" + strings.ToLower(j.City)))
	return hex.EncodeToString(sum[:6])
}

// matchWords maps word forms to one for matching titles, and level
// markers to digits: "Engineering" is "engineer", "II" is "2".
var matchWords = map[string]string{
	"engineering": "engineer", "engineers": "engineer", "development": "developer", "developers": "developer",
	"i": "1", "l1": "1", "ii": "2", "l2": "2", "iii": "3", "l3": "3", "iv": "4", "l4": "4",
}

// fillerWords don't tell two titles apart.
var fillerWords = []string{"the", "and", "for", "of", "a", "an", "at", "in", "with", "to"}

// titleSet is a title's distinct words for matching, sorted: NormTitle,
// then matchWords and fillerWords. Key keeps plain NormTitle, so stored
// keys don't change. "development" stays in "business development" and
// "research and development", where it isn't "developer".
func titleSet(title string) []string {
	var ts []string
	prev := ""
	for t := range strings.FieldsSeq(NormTitle(title)) {
		switch w, ok := matchWords[t]; {
		case t == "development" && (prev == "business" || prev == "research" || prev == "and"):
		case ok:
			t = w
		}
		prev = t
		if !slices.Contains(fillerWords, t) {
			ts = append(ts, t)
		}
	}
	slices.Sort(ts)
	return slices.Compact(ts)
}

// level is a title's level marker ("1" in "SDE 1" or "Engineer I"), or "".
func level(ts []string) string {
	for _, t := range ts {
		if len(t) == 1 && t[0] >= '1' && t[0] <= '9' {
			return t
		}
	}
	return ""
}

// jaccard is |a ∩ b| / |a ∪ b| for sorted sets.
func jaccard[T cmp.Ordered](a, b []T) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] == b[j]:
			inter++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// mayMatch is a cheap bound: the Jaccard similarity of sets of sizes m and
// n is at most min/max, so sizes that far apart can't reach t.
func mayMatch(m, n int, t float64) bool {
	return float64(min(m, n)) >= t*float64(max(m, n))
}

const (
	// Threshold is the title similarity at which two postings at the same
	// company with compatible locations are considered one.
	Threshold = 0.85
	// nearTitle is the title similarity at which such postings are one if
	// their descriptions are nearly the same text (descThreshold); Merge
	// also needs one title's words to contain the other's.
	nearTitle     = 0.5
	descThreshold = 0.8
	// minDescWords: shorter descriptions are mostly the company blurb that
	// all of its postings share.
	minDescWords = 100
	shingleWords = 5
)

// shingles returns the sorted, distinct hashes (FNV-1a) of desc's runs of
// shingleWords words, or nil if desc is too short to compare.
func shingles(desc string) []uint64 {
	ws := classify.Tokenize(desc)
	if len(ws) < minDescWords {
		return nil
	}
	out := make([]uint64, 0, len(ws)-shingleWords+1)
	for i := range len(ws) - shingleWords + 1 {
		h := uint64(14695981039346656037)
		for _, w := range ws[i : i+shingleWords] {
			for k := range len(w) {
				h = (h ^ uint64(w[k])) * 1099511628211
			}
			h = (h ^ ' ') * 1099511628211
		}
		out = append(out, h)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Merge deduplicates jobs, keeping the richest record of each group and
// listing every source it came from. Two jobs are one when they link to
// the same posting (see postingURLs), or are at the same company with
// compatible locations, no different level ("SDE 1", "SDE 2") and similar
// titles. After that, two postings on different sources are one when they
// have the same text (sameText), unless a third posting in all has it too:
// then the text is the company's template. all is every job that jobs was
// filtered from, so a filter can't change what merges; nil means jobs.
// Input order is preserved for the surviving records.
func Merge(jobs, all []model.Job) []model.Job {
	if all == nil {
		all = jobs
	}
	byCompany := map[string][]int{} // normalized company -> indices into out
	byURL := map[string]int{}       // postingURLs -> index into out
	byKey := map[string]int{}       // Key of every job in jobs -> index into out
	urls := postingURLs(jobs)
	var out []entry
	for i, j := range jobs {
		if j.Key == "" {
			j.Key = Key(&j)
		}
		if len(j.Sources) == 0 {
			j.Sources = []string{j.Source}
		}
		co, toks := NormCompany(j.Company), titleSet(j.Title)
		at := -1
		if idx, ok := byURL[urls[i]]; ok && urls[i] != "" {
			at = idx
		} else if co != "" {
			for _, idx := range byCompany[co] {
				e := &out[idx]
				if mayMatch(len(e.toks), len(toks), Threshold) && sameLevel(e.toks, toks) &&
					jaccard(e.toks, toks) >= Threshold && compatible(&e.job, &j) {
					at = idx
					break
				}
			}
		}
		if at >= 0 {
			out[at].job = combine(out[at].job, j)
		} else {
			at = len(out)
			byCompany[co] = append(byCompany[co], at)
			out = append(out, entry{job: j, toks: toks})
		}
		byKey[j.Key] = at
		if _, ok := byURL[urls[i]]; !ok && urls[i] != "" {
			byURL[urls[i]] = at
		}
	}

	// Description pass. Candidate pairs are rare, so only for them are the
	// company's other postings in all read.
	type pair struct {
		co   string // byCompany key: a URL merge may have kept another spelling
		a, b int
	}
	var pairs []pair
	for co, idxs := range byCompany {
		if co == "" {
			continue
		}
		for x, a := range idxs {
			for _, b := range idxs[x+1:] {
				if !shareSource(&out[a].job, &out[b].job) && sameText(&out[a], &out[b]) {
					pairs = append(pairs, pair{co, a, b})
				}
			}
		}
	}
	if len(pairs) == 0 {
		return jobsOf(out, nil)
	}
	want := map[string]bool{} // companies with a pair
	for _, p := range pairs {
		want[p.co] = true
	}
	others := map[string][]*entry{} // their jobs in all
	for i := range all {
		if co := NormCompany(all[i].Company); want[co] {
			others[co] = append(others[co], &entry{job: all[i], toks: titleSet(all[i].Title)})
		}
	}
	gone := make([]bool, len(out))
	for _, p := range pairs {
		e, f := &out[p.a], &out[p.b]
		template := slices.ContainsFunc(others[p.co], func(x *entry) bool {
			k := x.job.Key
			if k == "" {
				k = Key(&x.job)
			}
			if at, ok := byKey[k]; ok && (at == p.a || at == p.b) ||
				!ok && (slices.Equal(x.toks, e.toks) || slices.Equal(x.toks, f.toks)) {
				return false // a copy of e or f, not a third posting
			}
			return sameText(x, e) || sameText(x, f)
		})
		if !template {
			e.job = combine(e.job, f.job)
			gone[p.b] = true
		}
	}
	return jobsOf(out, gone)
}

// entry is a job being merged, with its titleSet and, once read, the
// shingles of its description.
type entry struct {
	job  model.Job
	toks []string
	desc []uint64
	read bool
}

func (e *entry) shingles() []uint64 {
	if !e.read {
		e.desc, e.read = shingles(e.job.Description), true
	}
	return e.desc
}

// sameText: one title's words contain the other's, the classified
// experience and job type are equal ("Senior Software Engineer" is not
// "Software Engineer"), and the descriptions are nearly the same text.
func sameText(e, f *entry) bool {
	return mayMatch(len(e.toks), len(f.toks), nearTitle) && sameLevel(e.toks, f.toks) &&
		subset(e.toks, f.toks) && compatible(&e.job, &f.job) &&
		e.job.Experience == f.job.Experience && e.job.JobType == f.job.JobType &&
		jaccard(e.shingles(), f.shingles()) >= descThreshold
}

// jobsOf returns the jobs of out that aren't gone.
func jobsOf(out []entry, gone []bool) []model.Job {
	res := make([]model.Job, 0, len(out))
	for i := range out {
		if gone == nil || !gone[i] {
			res = append(res, out[i].job)
		}
	}
	return res
}

// sameLevel: not two different level markers ("SDE 1", "SDE 2").
func sameLevel(a, b []string) bool {
	l, m := level(a), level(b)
	return l == "" || m == "" || l == m
}

// subset reports whether the smaller of two sorted sets is inside the other.
func subset(a, b []string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	i := 0
	for _, t := range b {
		if i < len(a) && a[i] == t {
			i++
		}
	}
	return i == len(a)
}

// trackingParams are query parameters that say where a click came from,
// not which posting it is.
var trackingParams = []string{"ref", "refid", "ref_src", "referrer", "src", "source", "trk", "trackingid",
	"gh_src", "lever-source", "lever-origin", "lever-via", "fbclid", "gclid"}

// postingURLs returns each job's URL normalized for matching, or "" when
// it can't name one posting: a site's front page or a one-segment path
// like /careers, or a URL some source gives for several of its jobs (a
// careers page every listing links to). Such a URL is dropped for every
// source, since it doesn't tell their jobs apart either.
func postingURLs(jobs []model.Job) []string {
	out := make([]string, len(jobs))
	perSource := map[[2]string]int{}
	for i := range jobs {
		out[i] = postingURL(jobs[i].URL)
		if out[i] != "" {
			perSource[[2]string{jobs[i].Source, out[i]}]++
		}
	}
	shared := map[string]bool{}
	for k, n := range perSource {
		if n > 1 {
			shared[k[1]] = true
		}
	}
	for i := range out {
		if shared[out[i]] {
			out[i] = ""
		}
	}
	return out
}

// postingURL lowercases the host and drops "www.", the fragment, a
// trailing slash or /apply, and tracking parameters.
func postingURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if host == "job-boards.greenhouse.io" {
		host = "boards.greenhouse.io"
	}
	path := strings.TrimSuffix(strings.TrimRight(u.EscapedPath(), "/"), "/apply")
	q := u.Query()
	for k := range q {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "utm_") || slices.Contains(trackingParams, lk) {
			q.Del(k)
		}
	}
	if strings.Count(path, "/") < 2 && len(q) == 0 {
		return ""
	}
	return host + path + "?" + q.Encode()
}

// shareSource reports whether a and b came from a source in common.
func shareSource(a, b *model.Job) bool {
	return slices.ContainsFunc(a.Sources, func(s string) bool { return slices.Contains(b.Sources, s) })
}

// compatible: same city, or overlapping countries, or one side unknown.
func compatible(a, b *model.Job) bool {
	if a.City != "" && b.City != "" {
		return strings.EqualFold(a.City, b.City)
	}
	if len(a.Countries) == 0 || len(b.Countries) == 0 {
		return true
	}
	for _, x := range a.Countries {
		if slices.Contains(b.Countries, x) {
			return true
		}
	}
	return false
}

// richness scores how complete a record is.
func richness(j *model.Job) int {
	n := min(len(j.Description), 3000)
	if j.SalaryMin != nil || j.SalaryMax != nil {
		n += 500
	}
	if j.City != "" {
		n += 100
	}
	if !j.PostedAt.IsZero() {
		n += 100
	}
	for _, unknown := range []bool{j.WorkMode == model.ModeUnknown, j.JobType == model.TypeUnknown, j.Experience == model.ExpUnknown} {
		if !unknown {
			n += 100
		}
	}
	return n
}

func combine(a, b model.Job) model.Job {
	keep, other := a, b
	if richness(&b) > richness(&a) {
		keep, other = b, a
	}
	keep.Key = a.Key // first-seen key stays stable for the tracker
	keep.Sources = union(a.Sources, b.Sources)
	keep.Tags = union(keep.Tags, other.Tags)
	keep.Countries = union(keep.Countries, other.Countries)
	if keep.PostedAt.IsZero() || (!other.PostedAt.IsZero() && other.PostedAt.Before(keep.PostedAt)) {
		keep.PostedAt = other.PostedAt // earliest posting date
	}
	if !keep.HasSalary() && other.HasSalary() {
		keep.SalaryMin, keep.SalaryMax, keep.Currency, keep.PayPeriod = other.SalaryMin, other.SalaryMax, other.Currency, other.PayPeriod
	}
	if keep.Paid == nil {
		keep.Paid = other.Paid
	}
	if keep.City == "" {
		keep.City = other.City
	}
	if keep.Location == "" {
		keep.Location = other.Location
	}
	if keep.WorkMode == model.ModeUnknown || keep.WorkMode == "" {
		keep.WorkMode = other.WorkMode
	}
	if keep.JobType == model.TypeUnknown || keep.JobType == "" {
		keep.JobType = other.JobType
	}
	if len(keep.Areas) == 0 {
		keep.Areas = other.Areas
	}
	if keep.VisaSponsorship == nil {
		keep.VisaSponsorship = other.VisaSponsorship
	}
	return keep
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range append(append([]string(nil), a...), b...) {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
