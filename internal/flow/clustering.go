package flow

import "time"

type clusterKey struct {
	component string
	key       string
}

func (s *State) findingCluster(workstream, source string, key clusterKey, now time.Time, window time.Duration) *Item {
	var best *Item
	for _, it := range s.Items {
		w := it.Watch
		if w == nil || it.Workstream != workstream || w.Source != source || w.Component != key.component || w.Key != key.key {
			continue
		}
		if it.Status == ItemDone || it.Status == ItemDropped || now.Sub(w.LastFindingAt) > window {
			continue
		}
		if best == nil || w.LastFindingAt.After(best.Watch.LastFindingAt) || (w.LastFindingAt.Equal(best.Watch.LastFindingAt) && it.ID > best.ID) {
			best = it
		}
	}
	return best
}
