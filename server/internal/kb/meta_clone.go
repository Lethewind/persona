package kb

import (
	"slices"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func cloneTagging(t Tagging) Tagging {
	t.Tags = slices.Clone(t.Tags)
	t.SensitiveCategories = slices.Clone(t.SensitiveCategories)
	t.LockedFields = slices.Clone(t.LockedFields)
	if t.Provenance != nil {
		out := make(map[string]kbwire.Provenance, len(t.Provenance))
		for k, v := range t.Provenance {
			v.Evidence = slices.Clone(v.Evidence)
			out[k] = v
		}
		t.Provenance = out
	}
	t.Excluded = cloneStringSliceMap(t.Excluded)
	return t
}

func cloneStringSliceMap(src map[string][]string) map[string][]string {
	if src == nil {
		return nil
	}
	out := make(map[string][]string, len(src))
	for k, v := range src {
		out[k] = slices.Clone(v)
	}
	return out
}

func cloneChat(c Chat) Chat {
	c.People = slices.Clone(c.People)
	c.Projects = slices.Clone(c.Projects)
	c.Tagging = cloneTagging(c.Tagging)
	if c.ReactionRefs != nil {
		refs := make([]ReactionRef, len(c.ReactionRefs))
		for i, ref := range c.ReactionRefs {
			ref.Reactions = slices.Clone(ref.Reactions)
			refs[i] = ref
		}
		c.ReactionRefs = refs
	}
	return c
}

func cloneProjectMerge(m *ProjectMerge) *ProjectMerge {
	if m == nil {
		return nil
	}
	cp := *m
	cp.Aliases = slices.Clone(m.Aliases)
	cp.People = slices.Clone(m.People)
	cp.Chats = slices.Clone(m.Chats)
	cp.Items = slices.Clone(m.Items)
	cp.Dirs = slices.Clone(m.Dirs)
	cp.Keywords = slices.Clone(m.Keywords)
	cp.Moments = slices.Clone(m.Moments)
	cp.Evicted = slices.Clone(m.Evicted)
	cp.Moved = slices.Clone(m.Moved)
	if m.Pinned != nil {
		s := *m.Pinned
		cp.Pinned = &s
	}
	if m.Locks != nil {
		l := *m.Locks
		l.Fields = slices.Clone(m.Locks.Fields)
		cp.Locks = &l
	}
	cp.Excluded = cloneStringSliceMap(m.Excluded)
	cp.Children = slices.Clone(m.Children)
	return &cp
}

func cloneProject(p Project) Project {
	p.Aliases = slices.Clone(p.Aliases)
	p.People = slices.Clone(p.People)
	p.Chats = slices.Clone(p.Chats)
	p.Items = slices.Clone(p.Items)
	p.Dirs = slices.Clone(p.Dirs)
	p.Keywords = slices.Clone(p.Keywords)
	p.Moments = slices.Clone(p.Moments)
	p.Merge = cloneProjectMerge(p.Merge)
	p.SourceURLs = slices.Clone(p.SourceURLs)
	if p.FieldCoverage != nil {
		out := make(map[string]projectFieldRecord, len(p.FieldCoverage))
		for k, v := range p.FieldCoverage {
			if v.Cutoff != nil {
				c := *v.Cutoff
				c.Sources = slices.Clone(v.Cutoff.Sources)
				v.Cutoff = &c
			}
			if v.BeforeRezone != nil {
				r := *v.BeforeRezone
				v.BeforeRezone = &r
			}
			out[k] = v
		}
		p.FieldCoverage = out
	}
	p.Milestones = slices.Clone(p.Milestones)
	p.Tagging = cloneTagging(p.Tagging)
	return p
}
