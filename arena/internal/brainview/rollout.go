package brainview

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Rollout is one revision of one arena-owned Deployment as the Brain sees
// it: the revision number, an opaque image id and when the rollout started
// and finished.
//
// The image reference and digest never reach the view. ImageID is
// HMAC-SHA256(salt, digest) truncated to 64 bits, keyed by a per-episode
// secret salt (KubernetesInput.ImageSalt) the Brain never sees. Within one
// episode the same image always has the same id, so the Brain can tell that a
// rollout changed the image, or put an earlier image back. Across episodes
// the ids of one image differ, and without the salt an id cannot be matched
// against a list of known digests.
type Rollout struct {
	Workload string `json:"workload"`
	Revision int    `json:"revision"`
	// ImageID is empty when the collector supplied no salt.
	ImageID string `json:"image_id,omitempty"`
	// Start is when the rollout to this revision began: the Progressing
	// condition's update time when the Deployment reported
	// NewReplicaSetCreated, else the first observation of the revision
	// still rolling out. Empty when every observation already showed it
	// complete (it began before anything was observed).
	Start *time.Time `json:"start,omitempty"`
	// End is when the rollout finished: the Progressing condition's update
	// time once the Deployment reported NewReplicaSetAvailable with every
	// desired replica updated and available. Empty while it is still
	// rolling out.
	End *time.Time `json:"end,omitempty"`
}

// imageIDPattern is the only shape an image id has in a view.
var imageIDPattern = regexp.MustCompile(`^img-[0-9a-f]{16}$`)

// imageIDBytes is the truncation: 8 bytes, 64 bits.
const imageIDBytes = 8

// ImageID is the opaque id of the images of one pod template under salt.
// Each reference contributes its digest (the part after "@") when it has
// one, else the whole reference; several containers are sorted first so the
// id does not depend on container order. An empty salt or no image gives "".
func ImageID(salt []byte, images []string) string {
	if len(salt) == 0 || len(images) == 0 {
		return ""
	}
	keys := make([]string, 0, len(images))
	for _, ref := range images {
		if i := strings.LastIndex(ref, "@"); i >= 0 {
			ref = ref[i+1:]
		}
		keys = append(keys, ref)
	}
	sort.Strings(keys)
	m := hmac.New(sha256.New, salt)
	m.Write([]byte(strings.Join(keys, "\n")))

	return "img-" + hex.EncodeToString(m.Sum(nil)[:imageIDBytes])
}

// rolloutObservation is what one Deployment read says about its revision.
type rolloutObservation struct {
	workload string
	revision int
	imageID  string
	at       time.Time
	// started is the NewReplicaSetCreated update time, when reported.
	started *time.Time
	// complete is true when every desired replica is updated and
	// available; finished is the controller's completion time if reported.
	complete bool
	finished *time.Time
}

// rollouts folds the Deployment observations into one Rollout per
// (workload, revision), in canonical order.
func rollouts(obs []rolloutObservation) []Rollout {
	type key struct {
		workload string
		revision int
	}
	byKey := map[key]*Rollout{}
	earlier := func(cur *time.Time, t time.Time) *time.Time {
		if cur == nil || t.Before(*cur) {
			return &t
		}

		return cur
	}
	for _, o := range obs {
		k := key{o.workload, o.revision}
		r := byKey[k]
		if r == nil {
			r = &Rollout{Workload: o.workload, Revision: o.revision}
			byKey[k] = r
		}
		if r.ImageID == "" || (o.imageID != "" && o.imageID < r.ImageID) {
			r.ImageID = o.imageID
		}
		if o.started != nil {
			r.Start = earlier(r.Start, *o.started)
		}
		if !o.complete {
			r.Start = earlier(r.Start, o.at)

			continue
		}
		end := o.at
		if o.finished != nil {
			end = *o.finished
		}
		r.End = earlier(r.End, end)
	}

	out := make([]Rollout, 0, len(byKey))
	for _, r := range byKey {
		if r.Start != nil && r.End != nil && r.End.Before(*r.Start) {
			// A completion time older than the observed start comes from a
			// controller clock or a coarse timestamp; the rollout finished
			// no earlier than it started.
			end := *r.Start
			r.End = &end
		}
		out = append(out, *r)
	}
	sortRollouts(out)

	return out
}

func sortRollouts(rs []Rollout) {
	sortedByKey(rs, func(a, b Rollout) int {
		if c := cmpString(a.Workload, b.Workload); c != 0 {
			return c
		}

		return a.Revision - b.Revision
	})
}

func validateRollouts(bad func(string, ...any), rs []Rollout) {
	for i, r := range rs {
		checkPattern(bad, "rollouts.workload", r.Workload, serviceNamePattern, true)
		checkPattern(bad, "rollouts.image_id", r.ImageID, imageIDPattern, false)
		if r.Revision < 0 {
			bad("rollouts[%d]: revision", i)
		}
		if r.Start != nil && r.End != nil && r.End.Before(*r.Start) {
			bad("rollouts[%d]: ends before it starts", i)
		}
	}
}
