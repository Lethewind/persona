package main

// gatewaySessions collapses the local five-minute episode view back to the
// official portal's stable Session view. The portal's Session is the native
// record boundary. Episode boundaries are useful for internal processing, but
// they must not become separate top-level cards in the official journal.
func gatewaySessions(groups []segment) []segment {
	if len(groups) == 0 {
		return nil
	}
	bySession := make(map[string]int, len(groups))
	out := make([]segment, 0, len(groups))
	for _, g := range groups {
		if len(g.Lines) == 0 {
			continue
		}
		session := g.Lines[0].Session
		if session == "" {
			out = append(out, g)
			continue
		}
		i, ok := bySession[session]
		if !ok {
			merged := makeSegment(append([]line(nil), g.Lines...))
			merged.Source = g.Source
			// Keep the portal Session as the view key. The digest ledger uses the
			// same native Session key, so the timeline can attach the local
			// semantic digest and still navigate the complete raw transcript.
			merged.Key = session
			bySession[session] = len(out)
			out = append(out, merged)
			continue
		}
		mergedLines := append(append([]line(nil), out[i].Lines...), g.Lines...)
		merged := makeSegment(mergedLines)
		merged.Key = session
		merged.Source = out[i].Source
		if merged.Source == "" {
			merged.Source = g.Source
		}
		out[i] = merged
	}
	return out
}
