// Package privacy provides local checks shared by the assistant adapters.
package privacy

import "regexp"

// Credential flags common credential formats before text is copied or shared.
// A negative result does not replace the owner's review.
var Credential = regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----|#(?:k|join|local)=|[\w-]{43}\.[\w-]{22}|(?:sk-|ghp_|github_pat_)[\w-]{12,}|bearer\s+\S{10,}|(?:api[_-]?key|password|token)["']?\s*[:=]\s*["']?[^\s"']{8,}`)
