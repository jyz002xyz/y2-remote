# y2-capture のビルド。2026-12-15 の決定の安全対策を必ず付ける：
#   強化のオプション（スタックの保護、_FORTIFY_SOURCE=3、PIE、RELRO と即時の束縛、警告はすべてエラー）
#   AddressSanitizer・UndefinedBehaviorSanitizer のビルド（make san、make test-san）
#   受け取ったデータを扱う部分の fuzz（make fuzz：clang の libFuzzer。make fuzz-gcc：clang がないときの乱数の入力）
#
#   make            通常のビルド（out/y2-capture、out/y2-cursor-probe、試験）
#   make test       単体テスト（通常のビルド）
#   make san        サニタイザのビルド（out/san/…）
#   make test-san   単体テストと fuzz-gcc（サニタイザのビルド）
#   make check      test と test-san
#   make fuzz       libFuzzer（clang が要る。FUZZ_SECONDS 秒）
#   make install PREFIX=…   out/y2-capture を $(PREFIX)/bin に置く（root の要らない場所に）
#   make clean

CC ?= cc
# libFuzzer をリンクできる clang を選ぶ（clang 21 は実行時ライブラリ libclang-rt-21-dev がないとリンクできない。
# この環境では clang-18 の実行時ライブラリが入っている。2026-12-15）
CLANG ?= $(shell for c in clang clang-21 clang-18; do printf 'int LLVMFuzzerTestOneInput(const char *d, unsigned long n) { (void)d; (void)n; return 0; }\n' | $$c -x c -fsanitize=fuzzer,address -o /dev/null - >/dev/null 2>&1 && { echo $$c; break; }; done)
PREFIX ?= $(HOME)/.local
FUZZ_SECONDS ?= 60
PKGS_PW := libpipewire-0.3 libspa-0.2
PKGS_GST := gstreamer-1.0 gstreamer-app-1.0 gstreamer-allocators-1.0 gstreamer-video-1.0
# 外部のヘッダの警告は -Werror の対象にしない（-isystem）
PW_CFLAGS := $(patsubst -I%,-isystem %,$(shell pkg-config --cflags $(PKGS_PW)))
PW_LIBS := $(shell pkg-config --libs $(PKGS_PW))
GST_CFLAGS := $(patsubst -I%,-isystem %,$(shell pkg-config --cflags $(PKGS_GST)))
GST_LIBS := $(shell pkg-config --libs $(PKGS_GST))

WARN := -Wall -Wextra -Werror -Wformat=2 -Wformat-security -Wshadow -Wpointer-arith -Wvla -Wstrict-prototypes \
	-Wmissing-prototypes -Wnull-dereference -Wimplicit-fallthrough
COMMON := -std=gnu11 -g $(WARN) -fno-strict-aliasing -fstack-protector-strong -fstack-clash-protection -fcf-protection
HARDEN_CFLAGS := $(COMMON) -O2 -D_FORTIFY_SOURCE=3 -fPIE
HARDEN_LDFLAGS := -pie -Wl,-z,relro,-z,now -Wl,-z,noexecstack -Wl,--as-needed
# サニタイザのビルドでは _FORTIFY_SOURCE を外す（AddressSanitizer と重ねない）
SAN_CFLAGS := $(COMMON) -O1 -fPIE -fno-omit-frame-pointer -fsanitize=address,undefined -fno-sanitize-recover=all
SAN_LDFLAGS := -pie -fsanitize=address,undefined -Wl,-z,relro,-z,now -Wl,-z,noexecstack
FUZZ_CFLAGS := -std=gnu11 -g -O1 -Wall -Wextra -Werror -fsanitize=fuzzer,address,undefined -fno-sanitize-recover=all

LIB := cursor_meta.c cursor_track.c frame.c
HDR := cursor_meta.h cursor_track.h frame.h
TEST_RUN := ASAN_OPTIONS=detect_leaks=1:abort_on_error=1 UBSAN_OPTIONS=print_stacktrace=1:halt_on_error=1

.PHONY: all san test test-san check fuzz fuzz-gcc install clean
all: out/y2-capture out/y2-cursor-probe out/test-cursor-meta out/test-capture-parts
san: out/san/y2-capture out/san/y2-cursor-probe out/san/test-cursor-meta out/san/test-capture-parts out/san/fuzz-gcc

out/y2-capture: capture.c $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) $(GST_CFLAGS) -o $@ capture.c $(LIB) $(HARDEN_LDFLAGS) $(PW_LIBS) $(GST_LIBS)
out/y2-cursor-probe: probe.c $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) -o $@ probe.c $(LIB) $(HARDEN_LDFLAGS) $(PW_LIBS)
out/test-cursor-meta: test_cursor_meta.c $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(HARDEN_LDFLAGS)
out/test-capture-parts: test_capture_parts.c $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(HARDEN_LDFLAGS)

out/san/y2-capture: capture.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) $(GST_CFLAGS) -o $@ capture.c $(LIB) $(SAN_LDFLAGS) $(PW_LIBS) $(GST_LIBS)
out/san/y2-cursor-probe: probe.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -o $@ probe.c $(LIB) $(SAN_LDFLAGS) $(PW_LIBS)
out/san/test-cursor-meta: test_cursor_meta.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(SAN_LDFLAGS)
out/san/test-capture-parts: test_capture_parts.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(SAN_LDFLAGS)
out/san/fuzz-gcc: fuzz_targets.c fuzz_driver.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -o $@ fuzz_targets.c fuzz_driver.c $(LIB) $(SAN_LDFLAGS)
out/fuzz: fuzz_targets.c $(LIB) $(HDR) | out
	@test -n "$(CLANG)" || { echo "libFuzzer をリンクできる clang がありません（sudo ./scripts/setup-capture-build.sh --fuzz）" >&2; exit 1; }
	$(CLANG) $(FUZZ_CFLAGS) $(PW_CFLAGS) -o $@ fuzz_targets.c $(LIB)

out out/san out/corpus:
	mkdir -p $@

test: out/test-cursor-meta out/test-capture-parts
	./out/test-cursor-meta
	./out/test-capture-parts
test-san: out/san/test-cursor-meta out/san/test-capture-parts out/san/fuzz-gcc
	$(TEST_RUN) ./out/san/test-cursor-meta
	$(TEST_RUN) ./out/san/test-capture-parts
	$(TEST_RUN) ./out/san/fuzz-gcc 300000
check: test test-san

fuzz: out/fuzz | out/corpus
	$(TEST_RUN) ./out/fuzz -max_total_time=$(FUZZ_SECONDS) -max_len=600000 -rss_limit_mb=4096 out/corpus
fuzz-gcc: out/san/fuzz-gcc
	$(TEST_RUN) ./out/san/fuzz-gcc 3000000

install: out/y2-capture
	install -D -m 0755 out/y2-capture $(PREFIX)/bin/y2-capture

clean:
	rm -rf out
