// cmd/stt-preview reads one canonical stt-pack/1 file and writes
// human-inspectable derived artefacts to an output directory.
//
// It exists so an administrator can eyeball the real projection of a
// specific lecture without uploading anything: the emitted slim JSON is
// byte-identical (before gzip) to what the publisher would PUT to R2,
// which makes it straightforward to compare the transcript blocks
// against the STT suite's own <stem>.markers.txt file.
//
// The tool performs no network I/O and never touches R2 or the catalog.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mikebarb/labriideas-publisher/pkg/stt"
)

func main() {
	var (
		inPath = flag.String("in", "", "path to a canonical <stem>.stt.json file (required)")
		outDir = flag.String("out", "./out", "output directory (created if missing)")
		target = flag.String("target", "", "optional target MP3 filename for stem/audio-hash validation; defaults to the pack's own source.file")
	)
	flag.Parse()

	if *inPath == "" {
		fmt.Fprintln(os.Stderr, "usage: stt-preview -in <path/to/Lecture.stt.json> [-out DIR] [-target Lecture.mp3]")
		os.Exit(2)
	}

	if err := run(*inPath, *outDir, *target); err != nil {
		fmt.Fprintf(os.Stderr, "stt-preview: %v\n", err)
		os.Exit(1)
	}
}

func run(inPath, outDir, target string) error {
	raw, err := os.ReadFile(inPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", inPath, err)
	}

	// Peek at source.file before PrepareUpload so we can default the target
	// MP3 from the pack itself. A malformed pack fails here first, which
	// is still a clean, informative hard reject.
	var peek struct {
		Source struct {
			File      string `json:"file"`
			AudioHash string `json:"audio_hash"`
		} `json:"source"`
	}
	if err := json.Unmarshal(raw, &peek); err != nil {
		return fmt.Errorf("parse pack for source.file: %w", err)
	}

	mp3Name := target
	if mp3Name == "" {
		mp3Name = peek.Source.File
	}
	if mp3Name == "" {
		return fmt.Errorf("pack has no source.file and no -target was given")
	}

	// PrepareUpload is the real publisher entry point: it validates the
	// pack, enforces the stem and audio-hash hard gates, and produces the
	// exact gzipped bytes that would be uploaded to R2. Using it here
	// makes the preview genuinely representative of production output.
	// Passing the pack's own audio_hash is trivially self-consistent;
	// -target exists so a mismatch can be demonstrated explicitly.
	pc, err := stt.PrepareUpload(raw, mp3Name, peek.Source.AudioHash)
	if err != nil {
		return err
	}

	stem, err := stt.Stem(mp3Name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}

	written := []string{}

	// 1. Compact slim JSON — byte-identical to the payload after R2 gunzips
	//    it. This is the document whose SHA-256 becomes slim-hash.
	if err := writeFile(filepath.Join(outDir, stem+".slim.json"), pc.SlimJSON); err != nil {
		return err
	}
	written = append(written, stem+".slim.json")

	// 2. Pretty-printed clone for human viewing. Intentionally not used
	//    for hashing (its indentation differs from the compact form).
	prettySlim, err := json.MarshalIndent(pc.Slim, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal pretty slim: %w", err)
	}
	if err := writeFile(filepath.Join(outDir, stem+".slim.pretty.json"), append(prettySlim, '\n')); err != nil {
		return err
	}
	written = append(written, stem+".slim.pretty.json")

	// 3. Gzipped slim — exactly what R2 receives. Useful for eyeballing the
	//    final wire size, and to confirm the browser's DecompressionStream
	//    will read it without modification.
	if err := writeFile(filepath.Join(outDir, stem+".slim.json.gz"), pc.SlimGz); err != nil {
		return err
	}
	written = append(written, stem+".slim.json.gz")

	// 4. Singleton abstract index entry, shaped like an entry inside
	//    abstracts.json.gz. Lets the admin see exactly what the publisher
	//    would include for this lecture before running the crawl.
	abstractDoc := map[string]any{
		"release": fmt.Sprintf("stt-preview-%s", time.Now().UTC().Format("2006-01-02T15:04:05Z")),
		"count":   1,
		"abstracts": []map[string]string{
			{
				"filename":      mp3Name,
				"abstract":      pc.Slim.Abstract,
				"abstract-hash": pc.AbstractHash,
			},
		},
	}
	abstractJSON, err := json.MarshalIndent(abstractDoc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal abstract preview: %w", err)
	}
	if err := writeFile(filepath.Join(outDir, stem+".abstract.json"), append(abstractJSON, '\n')); err != nil {
		return err
	}
	written = append(written, stem+".abstract.json")

	// 5. Human-readable transcript in the same visual style as the STT
	//    suite's <stem>.markers.txt. Uses each block's exact t so the
	//    first column is directly comparable to the markers file.
	if err := writeFile(filepath.Join(outDir, stem+".transcript.txt"), renderTranscript(pc.Slim)); err != nil {
		return err
	}
	written = append(written, stem+".transcript.txt")

	// Terminal summary.
	fmt.Printf("input            %s\n", inPath)
	fmt.Printf("target MP3       %s\n", mp3Name)
	fmt.Printf("output dir       %s\n", outDir)
	fmt.Printf("blocks           %d\n", len(pc.Slim.Blocks))
	fmt.Printf("duration         %.3fs\n", pc.Slim.DurationSeconds)
	fmt.Printf("reviewed         %v\n", pc.Slim.Reviewed)
	if pc.Slim.Abstract != "" {
		fmt.Printf("abstract         %d chars\n", len(pc.Slim.Abstract))
	} else {
		fmt.Printf("abstract         (none)\n")
	}
	fmt.Printf("stt-hash         %s\n", pc.STTHash)
	fmt.Printf("slim-hash        %s\n", pc.SlimHash)
	if pc.AbstractHash != "" {
		fmt.Printf("abstract-hash    %s\n", pc.AbstractHash)
	} else {
		fmt.Printf("abstract-hash    (empty — no abstract present)\n")
	}
	for _, w := range pc.Warnings {
		fmt.Printf("WARNING          %s\n", w)
	}
	fmt.Println()
	fmt.Println("wrote:")
	for _, name := range written {
		fmt.Printf("  %s\n", name)
	}
	return nil
}

func writeFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// renderTranscript formats blocks in the same visual shape as the STT
// suite's <stem>.markers.txt: one marker line per minute followed by that
// minute's prose. Marker text uses the block's exact t (so a block whose
// first segment starts at 61.4 shows (01:01) rather than (01:00)), which
// is what makes the tool useful for side-by-side comparison.
func renderTranscript(s *stt.Slim) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "schema:           %s\n", s.Schema)
	fmt.Fprintf(&b, "source_file:      %s\n", s.SourceFile)
	fmt.Fprintf(&b, "duration_seconds: %.3f\n", s.DurationSeconds)
	fmt.Fprintf(&b, "reviewed:         %v\n", s.Reviewed)
	fmt.Fprintf(&b, "blocks:           %d\n", len(s.Blocks))
	fmt.Fprintln(&b)
	if s.Abstract != "" {
		b.WriteString("ABSTRACT\n--------\n")
		b.WriteString(s.Abstract)
		b.WriteString("\n\n")
	}
	b.WriteString("TRANSCRIPT\n----------\n")
	for _, blk := range s.Blocks {
		fmt.Fprintf(&b, "(%s) %s\n\n", formatMarker(blk.T), blk.Text)
	}
	return []byte(b.String())
}

// formatMarker renders a seek time as (H:MM:SS) when at or above an hour,
// otherwise (MM:SS). This is exactly the format the browser will derive
// from the same numeric t value, so the preview shows human times that
// match what listeners will see.
func formatMarker(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	total := int(seconds)
	h := total / 3600
	m := (total % 3600) / 60
	sec := total % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%02d:%02d", m, sec)
}
