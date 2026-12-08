package model

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	AllTypes      = []string{TypeEpic, TypeStory, TypeTask, TypeBug}
	AllStatuses   = []string{StatusOpen, StatusInProgress, StatusReview, StatusBlocked, StatusDone, StatusCancelled}
	AllPriorities = []string{PriorityLow, PriorityMedium, PriorityHigh, PriorityCritical}

	projectIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	elementIDRE = regexp.MustCompile(`^(EPIC|STORY|TASK|BUG)-([0-9]{1,8}|[0-9]{6}-[a-z0-9]{6})$`)
)

func ValidProjectID(id string) bool { return projectIDRE.MatchString(id) }
func ValidElementID(id string) bool { return elementIDRE.MatchString(strings.ToUpper(id)) }
func ValidType(t string) bool       { return slices.Contains(AllTypes, t) }
func ValidStatus(s string) bool     { return slices.Contains(AllStatuses, s) }
func ValidPriority(p string) bool   { return slices.Contains(AllPriorities, p) }
func IsTerminal(s string) bool      { return s == StatusDone || s == StatusCancelled }

func PriorityRank(p string) int {
	switch p {
	case PriorityCritical:
		return 0
	case PriorityHigh:
		return 1
	case PriorityMedium, "":
		return 2
	case PriorityLow:
		return 3
	default:
		return 4
	}
}

// ValidateResourceName ensures a clean POSIX relative path with no traversal,
// leading slash, backslash, or control characters.
func ValidateResourceName(name string) error {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) {
		return NewError(ErrInvalidResource, "resource name must be a non-empty UTF-8 relative path")
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.Contains(name, "\\") {
		return NewError(ErrInvalidResource, "resource name must be a clean relative POSIX path")
	}
	for _, r := range name {
		if r == 0 || unicode.IsControl(r) {
			return NewError(ErrInvalidResource, "resource name contains control characters")
		}
	}
	parts := strings.Split(name, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return NewError(ErrInvalidResource, "resource name must not contain empty or dot path segments")
		}
	}
	if path.Clean(name) != name {
		return NewError(ErrInvalidResource, "resource name is not canonical")
	}
	return nil
}

// ValidateLinkURI validates a link attachment target (http/https/file URI or clean repo-relative path).
func ValidateLinkURI(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || !utf8.ValidString(raw) {
		return NewError(ErrInvalidResource, "link target must be non-empty UTF-8")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r == 0 || unicode.IsControl(r) }) {
		return NewError(ErrInvalidResource, "link target contains control characters")
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file") {
			return NewError(ErrInvalidResource, "link URI scheme must be http, https, or file")
		}
		if (u.Scheme == "http" || u.Scheme == "https") && u.Host == "" {
			return NewError(ErrInvalidResource, "http/https link requires a host")
		}
		return nil
	}
	// Repo-relative path link
	if strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") {
		return NewError(ErrInvalidResource, "relative link must be a POSIX relative path")
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return NewError(ErrInvalidResource, "relative link must not traverse outside workspace")
		}
	}
	return nil
}

func NormalizeLabels(labels []string) []string {
	if len(labels) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(labels))
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		l = strings.TrimSpace(strings.ToLower(l))
		if l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

func UniqueSorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	cp := append([]string(nil), in...)
	sort.Strings(cp)
	out := make([]string, 0, len(cp))
	for _, s := range cp {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}

// AllowedParent checks hierarchy rules:
// epic: no parent; story: optional epic; task/bug: optional story or epic.
func AllowedParent(childType, parentType string) bool {
	if parentType == "" {
		return true
	}
	switch childType {
	case TypeEpic:
		return false
	case TypeStory:
		return parentType == TypeEpic
	case TypeTask, TypeBug:
		return parentType == TypeStory || parentType == TypeEpic
	default:
		return false
	}
}
