// Command dict-ja builds the Japanese conversion dictionary (internal/conv) from Mozc's open-source dictionary
// (src/data/dictionary_oss: dictionary00.txt to dictionary09.txt, connection_single_column.txt, id.def). Used by
// scripts/dict-ja/build.sh, which downloads those files at a fixed commit and checks them.
//
//	dict-ja -mozc DIR -out DIR
//
// Writes ja.<16 hex>.bin (the start of its SHA-256) into -out and prints its name.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jyz002xyz/y2-remote/gateway/internal/conv"
)

// unknownPOS is the part of speech used for a character not in the dictionary (a common noun)
const unknownPOS = "名詞,一般,*,*,*,*,*"

func main() {
	mozc := flag.String("mozc", "", "the folder with Mozc's dictionary_oss files")
	out := flag.String("out", "", "the folder to write the dictionary into")
	flag.Parse()
	if *mozc == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*mozc, *out); err != nil {
		fmt.Fprintln(os.Stderr, "dict-ja:", err)
		os.Exit(1)
	}
}

func run(dir, out string) error {
	unknown, err := findPOS(filepath.Join(dir, "id.def"), unknownPOS)
	if err != nil {
		return err
	}
	n, cm, err := readConnection(filepath.Join(dir, "connection_single_column.txt"))
	if err != nil {
		return err
	}
	w := &conv.Writer{N: n, Unknown: unknown, Conn: cm}
	words := 0
	for i := 0; i < 10; i++ {
		c, err := readWords(filepath.Join(dir, fmt.Sprintf("dictionary%02d.txt", i)), w)
		if err != nil {
			return err
		}
		words += c
	}
	data, err := w.Bytes()
	if err != nil {
		return err
	}
	name := conv.FileName(data)
	if err := os.WriteFile(filepath.Join(out, name), data, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s words=%d bytes=%d\n", name, words, len(data))
	return nil
}

// findPOS returns the id of a part of speech, after checking every line against the ids internal/conv knows (where a
// phrase ends).
func findPOS(path, want string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	found := -1
	for sc.Scan() {
		num, pos, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		id, err := strconv.Atoi(num)
		if err != nil {
			return 0, fmt.Errorf("%s: bad line %q", filepath.Base(path), sc.Text())
		}
		if err := conv.CheckPOS(id, pos); err != nil {
			return 0, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if pos == want {
			found = id
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	if found >= 0 {
		return found, nil
	}
	return 0, fmt.Errorf("%s: no %q", filepath.Base(path), want)
}

func readConnection(path string) (int, []int16, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, nil, fmt.Errorf("%s: empty", filepath.Base(path))
	}
	n, err := strconv.Atoi(strings.TrimSpace(sc.Text()))
	if err != nil || n <= 0 || n > 0xffff {
		return 0, nil, fmt.Errorf("%s: bad size", filepath.Base(path))
	}
	cm := make([]int16, 0, n*n)
	for sc.Scan() {
		v, err := strconv.Atoi(strings.TrimSpace(sc.Text()))
		if err != nil || v < -32768 || v > 32767 {
			return 0, nil, fmt.Errorf("%s: bad cost %q", filepath.Base(path), sc.Text())
		}
		cm = append(cm, int16(v))
	}
	if err := sc.Err(); err != nil {
		return 0, nil, err
	}
	if len(cm) != n*n {
		return 0, nil, fmt.Errorf("%s: %d costs, want %d", filepath.Base(path), len(cm), n*n)
	}
	return n, cm, nil
}

func readWords(path string, w *conv.Writer) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	c := 0
	for sc.Scan() {
		p := strings.Split(sc.Text(), "\t")
		if len(p) < 5 {
			continue
		}
		lid, e1 := strconv.Atoi(p[1])
		rid, e2 := strconv.Atoi(p[2])
		cost, e3 := strconv.Atoi(p[3])
		if e1 != nil || e2 != nil || e3 != nil {
			return c, fmt.Errorf("%s: bad line %q", filepath.Base(path), sc.Text())
		}
		if err := w.Add(p[0], lid, rid, cost, p[4]); err != nil {
			return c, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		c++
	}
	return c, sc.Err()
}
