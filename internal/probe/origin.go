package probe

import (
	"regexp"
	"strings"
)

// Origins of a reply, told by the shape of its message id. The board and the
// alert print them, so they are part of the API.
const (
	OriginAnthropic = "anthropic"
	OriginBedrock   = "bedrock"
	OriginVertex    = "vertex"
	// OriginOther is an id of no known shape: something between the model and
	// the probe wrote its own.
	OriginOther = "other"
	// OriginMixed says the requests of one run were answered by different
	// origins.
	OriginMixed = "mixed"
)

// anthropicID is the id the Anthropic API gives a message: "msg_01" and a
// base58 string.
var anthropicID = regexp.MustCompile(`^msg_01[1-9A-HJ-NP-Za-km-z]+$`)

// Origin names the platform that generated a reply from its message id, or ""
// when there is no id. An endpoint can rewrite the id, so an origin is what
// the endpoint shows, not a proof: its use is to notice when it changes.
func Origin(messageID string) string {
	switch {
	case messageID == "":
		return ""
	case strings.HasPrefix(messageID, "msg_bdrk_"):
		return OriginBedrock
	case strings.HasPrefix(messageID, "msg_vrtx_"):
		return OriginVertex
	case anthropicID.MatchString(messageID):
		return OriginAnthropic
	}
	return OriginOther
}

// Origin is the origin of the whole run: the one every answered request
// shares, OriginMixed when they differ, "" when no request was answered.
func (t *Trace) Origin() string {
	origin := ""
	for _, seen := range t.Origins {
		if origin != "" && origin != seen {
			return OriginMixed
		}
		origin = seen
	}
	return origin
}
