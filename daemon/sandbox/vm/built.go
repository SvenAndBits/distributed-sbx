package vm

import (
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// BuiltImageRef is the reference a project-built image is loaded under and
// booted from. It names the actual exported digest, not the topic or project:
// equal exports from different project builders share one runtime reference,
// a rebuild that changes nothing finds it already there, and a topic that is
// deleted and recreated does not pay for the image twice.
func BuiltImageRef(digest string) string {
	return sandbox.BuiltImagePrefix + strings.ToLower(strings.ReplaceAll(digest, ":", "-")) + ":latest"
}

// PreviousTopicImageRef is the reference releases before the digest-keyed
// cache loaded a topic's build under: one per topic, retagged by every
// rebuild. Nothing mints it any more; the node removes it when the topic
// that owned it is deleted, because no record of those images exists and
// nothing else would ever reclaim them.
func PreviousTopicImageRef(topicID string) string {
	return sandbox.BuiltImagePrefix + strings.ToLower(topicID) + ":latest"
}

// IsBuiltImage says whether a reference is one BuiltImageRef minted.
func IsBuiltImage(ref string) bool {
	return strings.HasPrefix(ref, sandbox.BuiltImagePrefix)
}
