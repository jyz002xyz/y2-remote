// Package conffile は、y2-remote のゲートウェイと helper の設定ファイルを読み、flag.FlagSet に反映する。
//
// 書き方（1 行に 1 つ。# で始まる行と空行は読み飛ばす）：
//
//	# コメント
//	listen = tailscale:8443
//	allow-host = host1.example.ts.net
//	allow-host = host1.example.net   # 複数指定できるフラグは、行を重ねる
//
// キーはコマンドラインのフラグの名前（先頭の - は付けない）。値の前後の空白と、全体を囲む "…" は取り除く。
// 行の途中の # はコメントにしない（値に含められる）。
//
// 読む順（後のものが前のものを上書きする。複数指定できるフラグは足していく）：
//
//  1. システムの設定 /etc/y2-remote/<name>.conf
//  2. 利用者ごとの設定 $XDG_CONFIG_HOME/y2-remote/<name>.conf（既定 ~/.config/y2-remote/<name>.conf）
//  3. コマンドラインのフラグ
//
// コマンドラインに -config <パス> があれば、1 と 2 の代わりにそのファイルだけを読む。-config none なら設定ファイルを読まない
// （試験・開発用）。
//
// 安全のため、次のときは読み込みを失敗にする（呼び出し側は起動を拒否する）：
//   - 知らないキー、-config 自体の指定、値のない行
//   - ファイルが、持ち主以外に書き換えられる（グループかその他の書き込み権がある）
//   - ファイルの持ち主が、root でも、この処理を動かしている利用者でもない
package conffile

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// SystemDir は、システムの設定の置き場所。
const SystemDir = "/etc/y2-remote"

// FlagName は、設定ファイルを指定するフラグの名前。
const FlagName = "config"

// None は、-config に指定すると設定ファイルを読まない値。
const None = "none"

// Paths は、name（gateway・helper）の既定の設定ファイルを、読む順に返す。
func Paths(name string) []string {
	ps := []string{filepath.Join(SystemDir, name+".conf")}
	if dir, err := userConfigDir(); err == nil {
		ps = append(ps, filepath.Join(dir, "y2-remote", name+".conf"))
	}
	return ps
}

func userConfigDir() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" && filepath.IsAbs(d) {
		return d, nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".config"), nil
}

// ExplicitPath は、引数に -config（--config、-config=…）があれば、その値を返す。
func ExplicitPath(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		name := strings.TrimLeft(a, "-")
		if len(a)-len(name) == 0 || len(a)-len(name) > 2 {
			continue
		}
		if v, ok := strings.CutPrefix(name, FlagName+"="); ok {
			return v, true
		}
		if name == FlagName && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// Load は、args（コマンドラインの引数。-config を探すためだけに使う）に従って設定ファイルを読み、fs に反映する。
// 読んだファイルのパスを返す（存在しない既定のファイルは読み飛ばす。-config で指定したファイルがなければ失敗）。
// fs には、あらかじめ -config のフラグを定義しておくこと（コマンドラインの解析で受け付けるため）。
func Load(fset *flag.FlagSet, name string, args []string) ([]string, error) {
	paths, explicit := Paths(name), false
	if p, ok := ExplicitPath(args); ok {
		explicit = true
		if p == None || p == "" {
			return nil, nil
		}
		paths = []string{p}
	}
	var loaded []string
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			if !explicit && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return loaded, fmt.Errorf("設定ファイル %s を開けません: %w", p, err)
		}
		err = apply(fset, f, p)
		f.Close()
		if err != nil {
			return loaded, err
		}
		loaded = append(loaded, p)
	}
	return loaded, nil
}

// checkOwner は、ファイルの持ち主と権限を確かめる。
func checkOwner(f *os.File, path string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("設定ファイル %s は通常のファイルではありません", path)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("設定ファイル %s は持ち主以外も書き換えられます（権限 %v）。chmod go-w で直してください", path, st.Mode().Perm())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		if uid := int(sys.Uid); uid != 0 && uid != os.Getuid() {
			return fmt.Errorf("設定ファイル %s の持ち主（uid %d）が、root でもこの利用者（uid %d）でもありません", path, uid, os.Getuid())
		}
	}
	return nil
}

func apply(fset *flag.FlagSet, f *os.File, path string) error {
	if err := checkOwner(f, path); err != nil {
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok || key == "" {
			return fmt.Errorf("%s:%d: 「キー = 値」の形ではありません", path, n)
		}
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = val[1 : len(val)-1]
		}
		if key == FlagName {
			return fmt.Errorf("%s:%d: 設定ファイルの中で %s は指定できません", path, n, FlagName)
		}
		if fset.Lookup(key) == nil {
			return fmt.Errorf("%s:%d: 知らないキー %q です", path, n, key)
		}
		if err := fset.Set(key, val); err != nil {
			return fmt.Errorf("%s:%d: %s の値が不正です: %w", path, n, key, err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
