package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aac/act/internal/fold"
	"github.com/aac/act/internal/op"
)

// SkipReasonSupersededByRedaction is the `skipped_ops` reason for a source
// op file that a redaction in this repo replaced (docs/redaction-design.md
// §6.2). `act state export` / `act harvest` copy every op file this repo
// lacks by name; a source copy made before a redaction still holds the
// original file, under a name this repo no longer has, and copying it would
// put the removed text back on disk and into the next commit.
const SkipReasonSupersededByRedaction = "superseded_by_redaction"

// isoLayoutLegacyName is the pre-act-2f3d `<iso>` of an op file name, with
// colons (op.IsoLayout is the dash form act writes today). A re-issued op
// keeps its original's `<iso>`, so both forms are looked up.
const isoLayoutLegacyName = "2006-01-02T15:04:05.000Z"

// redactionGuard answers, for a source op file this repo lacks, whether a
// file in this repo shares its slot at a higher redaction generation. It
// lists each of this repo's shard directories at most once and indexes the
// names by `<iso>`, so the cost follows the candidates, not the tracker.
type redactionGuard struct {
	dirs map[string]map[string][]string // dir -> iso -> file names
}

func newRedactionGuard() *redactionGuard {
	return &redactionGuard{dirs: map[string]map[string][]string{}}
}

// supersededByRedaction reports whether the source op file src is
// superseded, by the fold's own slot rule (fold.Superseded), by an op file
// in hostDir — the directory of this repo the file would be copied into.
// The slot mates looked at are the files named `<iso>-*-<op_type>.json`
// for the source's `<iso>` in both the dash and the colon form. A source
// that does not parse as an op is not judged here and is copied as before.
func (g *redactionGuard) supersededByRedaction(src, hostDir string) (bool, error) {
	body, err := os.ReadFile(src)
	if err != nil {
		return false, err
	}
	env, err := op.UnmarshalTolerant(body)
	if err != nil {
		return false, nil
	}
	byISO, err := g.list(hostDir)
	if err != nil {
		return false, err
	}
	t := time.UnixMilli(env.HLC.Wall).UTC()
	suffix := "-" + env.OpType + ".json"
	envs := []op.Envelope{env}
	for _, iso := range []string{t.Format(op.IsoLayout), t.Format(isoLayoutLegacyName)} {
		for _, name := range byISO[iso] {
			if !strings.HasSuffix(name, suffix) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(hostDir, name))
			if err != nil {
				return false, err
			}
			mate, err := op.UnmarshalTolerant(b)
			if err != nil {
				continue
			}
			envs = append(envs, mate)
		}
	}
	if len(envs) == 1 {
		return false, nil
	}
	return fold.Superseded(envs)[0], nil
}

// list returns hostDir's file names indexed by their `<iso>` prefix (the
// first len(op.IsoLayout) bytes; both forms have that width). A directory
// that does not exist lists as empty.
func (g *redactionGuard) list(hostDir string) (map[string][]string, error) {
	if m, ok := g.dirs[hostDir]; ok {
		return m, nil
	}
	m := map[string][]string{}
	entries, err := os.ReadDir(hostDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	width := len(op.IsoLayout)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || len(name) <= width || name[width] != '-' {
			continue
		}
		m[name[:width]] = append(m[name[:width]], name)
	}
	g.dirs[hostDir] = m
	return m, nil
}
