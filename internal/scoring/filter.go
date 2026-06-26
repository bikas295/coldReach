package scoring

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// includeKeywords marks a role as engineering-relevant (title check).
var includeKeywords = []string{
	"backend", "platform", "infrastructure", "infra", "sde",
	"software engineer", "software developer", "swe",
	"golang", "go developer", "devops", "site reliability", "sre",
	"data engineer", "ml engineer", "machine learning", "ai engineer",
	"systems engineer", "full stack", "fullstack", "full-stack",
	"api", "distributed", "cloud engineer", "engineering",
}

// excludeKeywords disqualify a role (applied AFTER include — exclude wins).
var excludeKeywords = []string{
	"account executive", "account manager", "sales", "marketing",
	"recruiter", "recruiting", "designer", "ux", "ui designer",
	"product manager", "pm ", " pm", "hr ", "human resources",
	"finance", "legal", "counsel", "customer success", "customer support",
	"support engineer", "content", "copywriter",
	"operations manager", "office manager", "executive assistant",
}

// jdFallbackKeywords let through HN posts with generic titles.
var jdFallbackKeywords = []string{
	"golang", "go ", "backend", "distributed", "microservice",
}

// seniorityExclude excludes roles that are clearly too senior when
// maxExpYears is configured. Checked only when maxExpYears > 0.
var seniorityExclude = []string{
	"staff ", "principal ", "distinguished ", "fellow ",
	"vp of", "director of", "head of engineering", "chief ",
}

// expRegexp extracts the minimum years of experience from JD text.
// Matches patterns like "3+ years", "5-7 years", "minimum 4 years".
var expRegexp = regexp.MustCompile(`(\d+)\s*[\+\-–]\s*(?:\d+\s+)?years?`)

// FilterResult carries the outcome of HardFilter along with soft signals.
type FilterResult struct {
	Pass            bool
	MinExpRequired  int    // parsed from JD, 0 if unknown
	ExperienceFlag  string // "over_experience" | "good_fit" | "unknown"
}

// HardFilter returns whether the lead should advance to LLM scoring.
// It never hard-excludes based on experience — over-experienced roles are
// still valuable as cold-email company signals.
func HardFilter(title, jdText string, postedAt *time.Time) bool {
	return hardFilterFull(title, jdText, postedAt, 0).Pass
}

// HardFilterWithExp is like HardFilter but also parses experience signals.
// maxExpYears=0 means no experience limit applied.
func HardFilterWithExp(title, jdText string, postedAt *time.Time, maxExpYears int) FilterResult {
	return hardFilterFull(title, jdText, postedAt, maxExpYears)
}

func hardFilterFull(title, jdText string, postedAt *time.Time, maxExpYears int) FilterResult {
	// Age filter: reject postings older than 45 days.
	if postedAt != nil {
		cutoff := time.Now().AddDate(0, 0, -45)
		if postedAt.Before(cutoff) {
			return FilterResult{Pass: false}
		}
	}

	titleLower := strings.ToLower(title)

	// Senior seniority hard-exclude when user has set a max experience cap.
	if maxExpYears > 0 && maxExpYears <= 3 {
		for _, kw := range seniorityExclude {
			if strings.Contains(titleLower, kw) {
				return FilterResult{Pass: false}
			}
		}
	}

	// Include check on title.
	titleIncluded := false
	for _, kw := range includeKeywords {
		if strings.Contains(titleLower, kw) {
			titleIncluded = true
			break
		}
	}

	// JD fallback for generic titles (HN posts etc).
	if !titleIncluded {
		jdSnippet := jdText
		if len(jdSnippet) > 500 {
			jdSnippet = jdSnippet[:500]
		}
		jdLower := strings.ToLower(jdSnippet)
		for _, kw := range jdFallbackKeywords {
			if strings.Contains(jdLower, kw) {
				minExp := parseMinExp(jdText)
				return FilterResult{Pass: true, MinExpRequired: minExp, ExperienceFlag: expFlag(minExp, maxExpYears)}
			}
		}
		return FilterResult{Pass: false}
	}

	// Exclude check (exclude wins over include).
	for _, kw := range excludeKeywords {
		if kw == "support engineer" {
			if strings.Contains(titleLower, "support engineer") &&
				!strings.Contains(titleLower, "software engineer") {
				return FilterResult{Pass: false}
			}
			continue
		}
		if strings.Contains(titleLower, kw) {
			return FilterResult{Pass: false}
		}
	}

	minExp := parseMinExp(jdText)
	return FilterResult{Pass: true, MinExpRequired: minExp, ExperienceFlag: expFlag(minExp, maxExpYears)}
}

// parseMinExp extracts the minimum years of experience from JD text.
// Returns 0 if not found.
func parseMinExp(jdText string) int {
	matches := expRegexp.FindStringSubmatch(strings.ToLower(jdText))
	if len(matches) >= 2 {
		if n, err := strconv.Atoi(matches[1]); err == nil {
			return n
		}
	}
	return 0
}

func expFlag(minExp, maxExpYears int) string {
	if minExp == 0 {
		return "unknown"
	}
	if maxExpYears > 0 && minExp > maxExpYears {
		return "over_experience"
	}
	return "good_fit"
}
