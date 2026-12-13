// SPDX-License-Identifier: BSD-3-Clause

package capdir

const (
	LineCost   = lineCost
	HeaderCost = headerCost
)

// Words are the words of each closed vocabulary the reader accepts, by vocabulary, in the order the package lists them.
func Words() map[string][]string {
	return map[string][]string{"phase": words(phases), "action": words(actions), "rule": words(rules),
		"outcome": words(outcomes), "stop": words(Stops()), "probe": words(ProbeIDs())}
}

func words[T ~string](list []T) []string {
	out := make([]string, len(list))
	for i, w := range list {
		out[i] = string(w)
	}
	return out
}
