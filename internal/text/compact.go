package text

import "sort"

const maintenanceThreshold = 8 * 1024 * 1024

type storageInterval struct{ start, end, dest int }

// Compaction is an immutable worker result. It may only be installed in the
// exact buffer lineage from which its task was captured.
type Compaction struct {
	version    int
	generation uint64
	skip       bool
	added      []byte
	addedLines []int
	pieces     []ptPiece
}

func (b *Buffer) NeedsCompaction() bool { return b.maintenanceBytes >= maintenanceThreshold }
func (b *Buffer) RetryCompaction() {
	b.maintenanceBytes = max(b.maintenanceBytes, maintenanceThreshold)
}

// CompactionTask captures the immutable piece list and backing-store prefixes.
// Appends never change existing bytes; the worker doesn't read mutable Buffer state.
// Undo history holds its own text, so only the current pieces reference storage.
func (b *Buffer) CompactionTask() func() *Compaction {
	if !b.NeedsCompaction() {
		return nil
	}
	b.maintenanceBytes = 0
	original, added := b.original, b.added
	pieces := collectPieces(b.root, nil)
	version, generation := b.Version, b.historyGeneration
	return func() *Compaction {
		result := &Compaction{version: version, generation: generation, skip: true}
		var refs [2][]storageInterval
		for _, p := range pieces {
			k := 0
			if p.added {
				k = 1
			}
			refs[k] = append(refs[k], storageInterval{start: p.start, end: p.start + p.len})
		}
		live := 0
		for k := range refs {
			intervals := refs[k]
			sort.Slice(intervals, func(i, j int) bool { return intervals[i].start < intervals[j].start })
			merged := intervals[:0]
			for _, r := range intervals {
				n := len(merged)
				if n > 0 && r.start <= merged[n-1].end {
					merged[n-1].end = max(merged[n-1].end, r.end)
				} else {
					merged = append(merged, r)
				}
			}
			for i := range merged {
				merged[i].dest = live
				live += merged[i].end - merged[i].start
			}
			refs[k] = merged
		}
		total := len(original) + len(added)
		waste := total - live
		if waste <= maintenanceThreshold || waste <= total/2 {
			return result
		}
		result.skip = false
		result.added = make([]byte, 0, live)
		for _, r := range refs[0] {
			result.added = append(result.added, original[r.start:r.end]...)
		}
		for _, r := range refs[1] {
			result.added = append(result.added, added[r.start:r.end]...)
		}
		result.addedLines = scanNewlinesBytes(result.added, 0, nil)
		out := make([]ptPiece, len(pieces))
		for i, p := range pieces {
			k := 0
			if p.added {
				k = 1
			}
			intervals := refs[k]
			at := sort.Search(len(intervals), func(i int) bool { return intervals[i].end > p.start })
			r := intervals[at]
			newStart := r.dest + p.start - r.start
			lfStart := sort.Search(len(result.addedLines), func(i int) bool { return result.addedLines[i] >= newStart })
			lfEnd := sort.Search(len(result.addedLines), func(i int) bool { return result.addedLines[i] >= newStart+p.len })
			out[i] = ptPiece{added: true, start: newStart, len: p.len, lfStart: lfStart, lfEnd: lfEnd}
		}
		result.pieces = out
		return result
	}
}
func (b *Buffer) InstallCompaction(c *Compaction) bool {
	if c.version != b.Version || c.generation != b.historyGeneration {
		return false
	}
	if c.skip {
		return true
	}
	b.original, b.origLines = "", nil
	b.added, b.addedLines = c.added, c.addedLines
	b.root = buildBalancedTree(c.pieces)
	b.cache, b.valid = "", false
	return true
}
