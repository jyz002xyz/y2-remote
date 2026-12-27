# Build of y2-capture. The safety measures decided on 2026-12-15 are always applied:
#   hardening options (stack protection, _FORTIFY_SOURCE=3, PIE, RELRO with immediate binding, all warnings are
#   errors)
#   AddressSanitizer / UndefinedBehaviorSanitizer builds (make san, make test-san)
#   fuzzing of the parts that handle received data (make fuzz: clang's libFuzzer; make fuzz-gcc: random inputs when
#   clang is not available)
#
#   make            normal build (out/y2-capture, out/y2-cursor-probe, tests)
#   make test       unit tests (normal build)
#   make san        sanitizer build (out/san/...)
#   make test-san   unit tests and fuzz-gcc (sanitizer build)
#   make check      test and test-san
#   make fuzz       libFuzzer (needs clang; FUZZ_SECONDS seconds)
#   make install PREFIX=...   installs out/y2-capture into $(PREFIX)/bin (a location that does not need root)
#   make clean

CC ?= cc
# pick a clang that can link libFuzzer (clang 21 cannot link without its runtime library libclang-rt-21-dev; on the
# development machine the clang-18 runtime library was installed, 2026-12-15)
CLANG ?= $(shell for c in clang clang-21 clang-18; do printf 'int LLVMFuzzerTestOneInput(const char *d, unsigned long n) { (void)d; (void)n; return 0; }\n' | $$c -x c -fsanitize=fuzzer,address -o /dev/null - >/dev/null 2>&1 && { echo $$c; break; }; done)
PREFIX ?= $(HOME)/.local
FUZZ_SECONDS ?= 60
PKGS_PW := libpipewire-0.3 libspa-0.2
PKGS_GST := gstreamer-1.0 gstreamer-app-1.0 gstreamer-allocators-1.0 gstreamer-video-1.0
# warnings from external headers are not subject to -Werror (-isystem)
PW_CFLAGS := $(patsubst -I%,-isystem %,$(shell pkg-config --cflags $(PKGS_PW)))
PW_LIBS := $(shell pkg-config --libs $(PKGS_PW))
GST_CFLAGS := $(patsubst -I%,-isystem %,$(shell pkg-config --cflags $(PKGS_GST)))
GST_LIBS := $(shell pkg-config --libs $(PKGS_GST))

WARN := -Wall -Wextra -Werror -Wformat=2 -Wformat-security -Wshadow -Wpointer-arith -Wvla -Wstrict-prototypes \
	-Wmissing-prototypes -Wnull-dereference -Wimplicit-fallthrough
COMMON := -std=gnu11 -g $(WARN) -fno-strict-aliasing -fstack-protector-strong -fstack-clash-protection -fcf-protection
HARDEN_CFLAGS := $(COMMON) -O2 -D_FORTIFY_SOURCE=3 -fPIE
HARDEN_LDFLAGS := -pie -Wl,-z,relro,-z,now -Wl,-z,noexecstack -Wl,--as-needed
# sanitizer builds drop _FORTIFY_SOURCE (do not combine it with AddressSanitizer)
SAN_CFLAGS := $(COMMON) -O1 -fPIE -fno-omit-frame-pointer -fsanitize=address,undefined -fno-sanitize-recover=all
SAN_LDFLAGS := -pie -fsanitize=address,undefined -Wl,-z,relro,-z,now -Wl,-z,noexecstack
FUZZ_CFLAGS := -std=gnu11 -g -O1 -Wall -Wextra -Werror -fsanitize=fuzzer,address,undefined -fno-sanitize-recover=all

LIB := cursor_meta.c cursor_track.c frame.c
HDR := cursor_meta.h cursor_track.h frame.h
TEST_RUN := ASAN_OPTIONS=detect_leaks=1:abort_on_error=1 UBSAN_OPTIONS=print_stacktrace=1:halt_on_error=1

.PHONY: all san test test-san test-size check fuzz fuzz-gcc install clean
all: out/y2-capture out/y2-cursor-probe out/test-cursor-meta out/test-capture-parts
san: out/san/y2-capture out/san/y2-cursor-probe out/san/test-cursor-meta out/san/test-capture-parts out/san/fuzz-gcc

out/y2-capture: capture.c sound.c sound.h $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) $(GST_CFLAGS) -o $@ capture.c sound.c $(LIB) $(HARDEN_LDFLAGS) $(PW_LIBS) $(GST_LIBS)
out/y2-cursor-probe: probe.c $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) -o $@ probe.c $(LIB) $(HARDEN_LDFLAGS) $(PW_LIBS)
out/test-cursor-meta: test_cursor_meta.c $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(HARDEN_LDFLAGS)
out/test-capture-parts: test_capture_parts.c $(LIB) $(HDR) | out
	$(CC) $(HARDEN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(HARDEN_LDFLAGS)

out/san/y2-capture: capture.c sound.c sound.h $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) $(GST_CFLAGS) -o $@ capture.c sound.c $(LIB) $(SAN_LDFLAGS) $(PW_LIBS) $(GST_LIBS)
out/san/y2-cursor-probe: probe.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -o $@ probe.c $(LIB) $(SAN_LDFLAGS) $(PW_LIBS)
out/san/test-cursor-meta: test_cursor_meta.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(SAN_LDFLAGS)
out/san/test-capture-parts: test_capture_parts.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -Wno-missing-prototypes -o $@ $< $(LIB) $(SAN_LDFLAGS)
out/san/fuzz-gcc: fuzz_targets.c fuzz_driver.c $(LIB) $(HDR) | out/san
	$(CC) $(SAN_CFLAGS) $(PW_CFLAGS) -o $@ fuzz_targets.c fuzz_driver.c $(LIB) $(SAN_LDFLAGS)
out/fuzz: fuzz_targets.c $(LIB) $(HDR) | out
	@test -n "$(CLANG)" || { echo "no clang that can link libFuzzer was found (sudo ./scripts/setup-capture-build.sh --fuzz)" >&2; exit 1; }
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
# --size: 2 is the exit status of the usage message (with --check, a good size gives another one)
test-size: out/y2-capture
	@for s in 16x16 1280x720 390x844; do ./out/y2-capture --size $$s --check >/dev/null 2>&1; \
		test $$? -ne 2 || { echo "--size $$s is refused" >&2; exit 1; }; done
	@for s in "" x 0x0 15x720 1280x15 99999x720 1280x99999 1280 1280x 01280x720 +1280x720 -1280x720 " 1280x720" "1280x720 " 1280x720x1 1280X720 1280.5x720; do \
		./out/y2-capture --size "$$s" --check >/dev/null 2>&1; \
		test $$? -eq 2 || { echo "--size \"$$s\" is not refused" >&2; exit 1; }; done
	@echo "size arguments: OK"
check: test test-san test-size

fuzz: out/fuzz | out/corpus
	$(TEST_RUN) ./out/fuzz -max_total_time=$(FUZZ_SECONDS) -max_len=600000 -rss_limit_mb=4096 out/corpus
fuzz-gcc: out/san/fuzz-gcc
	$(TEST_RUN) ./out/san/fuzz-gcc 3000000

install: out/y2-capture
	install -D -m 0755 out/y2-capture $(PREFIX)/bin/y2-capture

clean:
	rm -rf out
