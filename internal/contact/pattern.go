package contact

import (
	"net"
	"strings"
	"unicode"
)

// EngineeringRoles is the set of job titles we prefer when ranking contacts.
// Used both for Hunter result filtering and Apollo search queries.
var EngineeringRoles = []string{
	"cto", "chief technology officer",
	"vp engineering", "vp of engineering", "vice president engineering",
	"director of engineering", "engineering director",
	"head of engineering",
	"engineering manager", "engineering lead",
	"tech lead", "technical lead",
	"principal engineer", "staff engineer",
}

// isTechRole returns true if the title contains any engineering leadership keyword.
func isTechRole(title string) bool {
	t := strings.ToLower(title)
	for _, r := range EngineeringRoles {
		if strings.Contains(t, r) {
			return true
		}
	}
	return false
}

// roleScore returns a numeric priority for a title (higher = more preferred).
// Used to rank contacts when multiple are returned for the same company.
func roleScore(title string) int {
	t := strings.ToLower(title)
	switch {
	case strings.Contains(t, "cto") || strings.Contains(t, "chief technology"):
		return 100
	case strings.Contains(t, "vp engineering") || strings.Contains(t, "vp of engineering"):
		return 90
	case strings.Contains(t, "director of engineering") || strings.Contains(t, "head of engineering"):
		return 80
	case strings.Contains(t, "engineering manager"):
		return 70
	case strings.Contains(t, "tech lead") || strings.Contains(t, "technical lead"):
		return 60
	case strings.Contains(t, "principal") || strings.Contains(t, "staff engineer"):
		return 50
	case strings.Contains(t, "engineer") || strings.Contains(t, "developer"):
		return 20
	default:
		return 0
	}
}

// GuessEmails returns the most common email format guesses for a person at a domain.
// name should be "Firstname Lastname"; returns nil if inputs are unusable.
func GuessEmails(firstName, lastName, domain string) []string {
	first := sanitizeName(firstName)
	last := sanitizeName(lastName)
	if first == "" || last == "" || domain == "" {
		return nil
	}
	runes := []rune(first)
	f := string(runes[:1]) // first initial

	return []string{
		first + "@" + domain,
		first + "." + last + "@" + domain,
		f + last + "@" + domain,
		f + "." + last + "@" + domain,
		first + last + "@" + domain,
	}
}

// DomainHasMX returns true if the domain has at least one MX record.
// A cheap DNS-only check that the domain actually accepts email.
func DomainHasMX(domain string) bool {
	mx, err := net.LookupMX(domain)
	return err == nil && len(mx) > 0
}

func sanitizeName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
