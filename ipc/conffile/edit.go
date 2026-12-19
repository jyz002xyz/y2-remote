package conffile

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Entry は設定ファイルの 1 行（キーと値）。
type Entry struct {
	Key, Value string
}

// parseLine は 1 行を解釈する。コメントと空行は ok=false、形の誤りは err を返す。
func parseLine(raw string) (key, val string, ok bool, err error) {
	line := strings.TrimSpace(raw)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false, nil
	}
	key, val, found := strings.Cut(line, "=")
	key, val = strings.TrimSpace(key), strings.TrimSpace(val)
	if !found || key == "" {
		return "", "", false, errors.New("「キー = 値」の形ではありません")
	}
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		val = val[1 : len(val)-1]
	}
	return key, val, true, nil
}

// ParseFile は設定ファイルを読み、行の順にキーと値を返す（キーが正しいかは見ない。持ち主と権限は Load と同じく確かめる）。
// ファイルがなければ (nil, nil) を返す。
func ParseFile(path string) ([]Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	if err := checkOwner(f, path); err != nil {
		return nil, err
	}
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for n := 1; sc.Scan(); n++ {
		k, v, ok, err := parseLine(sc.Text())
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if ok {
			out = append(out, Entry{k, v})
		}
	}
	return out, sc.Err()
}

// CommandLineValues は、コマンドラインの引数で指定されたフラグの名前と値を返す（-name 値、--name=値。真偽のフラグは値なしで true）。
// boolFlags は値を取らないフラグの名前。フラグでない引数か -- で止まる。
func CommandLineValues(args []string, boolFlags map[string]bool) map[string][]string {
	out := map[string][]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		name := strings.TrimLeft(a, "-")
		if len(a)-len(name) > 2 || name == "" {
			break
		}
		if n, v, hasVal := strings.Cut(name, "="); hasVal {
			out[n] = append(out[n], v)
			continue
		}
		if boolFlags[name] {
			out[name] = append(out[name], "true")
			continue
		}
		if i+1 < len(args) {
			i++
			out[name] = append(out[name], args[i])
		}
	}
	return out
}

// UserPath は、name の利用者ごとの設定ファイルのパスを返す。
func UserPath(name string) (string, error) {
	dir, err := userConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "y2-remote", name+".conf"), nil
}

// Edit は設定ファイルの内容 src の、set のキーの行を書き換えた内容を返す。
// set の値が nil のキーは行を消す（既定に戻す）。値が複数なら行を重ねる。
// 書き換えるキーの行は、最初に現れた位置に新しい行を置き、2 つ目以降の行は消す。なかったキーは末尾に足す。
// コメント・空行・ほかのキーの行は、そのまま残す。
func Edit(src []byte, set map[string][]string, order []string) []byte {
	var out bytes.Buffer
	done := map[string]bool{}
	write := func(key string) {
		for _, v := range set[key] {
			fmt.Fprintf(&out, "%s = %s\n", key, quote(v))
		}
		done[key] = true
	}
	lines := strings.SplitAfter(string(src), "\n")
	for _, raw := range lines {
		if raw == "" {
			continue
		}
		k, _, ok, err := parseLine(raw)
		if err == nil && ok {
			if _, change := set[k]; change {
				if !done[k] {
					write(k)
				}
				continue
			}
		}
		out.WriteString(raw)
		if !strings.HasSuffix(raw, "\n") {
			out.WriteByte('\n')
		}
	}
	for _, k := range order {
		if _, change := set[k]; change && !done[k] && len(set[k]) > 0 {
			write(k)
		}
	}
	return out.Bytes()
}

// quote は、前後の空白や囲みの " が読み込みで落ちないよう、必要なときだけ値を "…" で囲む。
func quote(v string) string {
	if v == "" || v != strings.TrimSpace(v) || (len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"') {
		return `"` + v + `"`
	}
	return v
}

// WriteAtomic は、同じディレクトリの一時ファイルに書いてから rename で path を置き換える（0600）。
// ディレクトリがなければ 0700 で作る。
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
