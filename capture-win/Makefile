# Portable checks of y2-wincap's parsers on Linux (the Windows build is build.cmd, run by the CI windows job).
# The parts in src/protocol.* have no Windows dependencies, so they are also tested here with g++ and clang:
#
#   make test       unit tests (hardened build)
#   make test-san   unit tests under AddressSanitizer and UndefinedBehaviorSanitizer
#   make fuzz       libFuzzer (needs a clang that can link libFuzzer; FUZZ_SECONDS seconds)
#   make check      test and test-san
#   make clean

CXX ?= c++
CLANGXX ?= $(shell for c in clang++ clang++-21 clang++-18; do printf 'extern "C" int LLVMFuzzerTestOneInput(const unsigned char *d, unsigned long n) { (void)d; (void)n; return 0; }\n' | $$c -x c++ -fsanitize=fuzzer,address -o /dev/null - >/dev/null 2>&1 && { echo $$c; break; }; done)
FUZZ_SECONDS ?= 60

WARN := -Wall -Wextra -Werror -Wshadow -Wconversion -Wsign-conversion -Wnull-dereference -Wimplicit-fallthrough
COMMON := -std=c++17 -g $(WARN) -fstack-protector-strong -fcf-protection
HARDEN := $(COMMON) -O2 -D_FORTIFY_SOURCE=3 -D_GLIBCXX_ASSERTIONS -fPIE -pie -Wl,-z,relro,-z,now
SAN := $(COMMON) -O1 -fno-omit-frame-pointer -fsanitize=address,undefined -fno-sanitize-recover=all
FUZZ := -std=c++17 -g -O1 -Wall -Wextra -Werror -fsanitize=fuzzer,address,undefined -fno-sanitize-recover=all

SRC := src/protocol.cpp
HDR := src/protocol.h
RUN := ASAN_OPTIONS=detect_leaks=1:abort_on_error=1 UBSAN_OPTIONS=print_stacktrace=1:halt_on_error=1

.PHONY: test test-san fuzz check clean
test: out/test-protocol
	./out/test-protocol
test-san: out/san/test-protocol
	$(RUN) ./out/san/test-protocol
check: test test-san

out/test-protocol: tests/test_protocol.cpp $(SRC) $(HDR) | out
	$(CXX) $(HARDEN) -o $@ tests/test_protocol.cpp $(SRC)
out/san/test-protocol: tests/test_protocol.cpp $(SRC) $(HDR) | out/san
	$(CXX) $(SAN) -o $@ tests/test_protocol.cpp $(SRC)
out/fuzz-protocol: fuzz/fuzz_protocol.cpp $(SRC) $(HDR) | out
	@test -n "$(CLANGXX)" || { echo "no clang++ that can link libFuzzer was found" >&2; exit 1; }
	$(CLANGXX) $(FUZZ) -o $@ fuzz/fuzz_protocol.cpp $(SRC)

fuzz: out/fuzz-protocol | out/corpus
	$(RUN) ./out/fuzz-protocol -max_total_time=$(FUZZ_SECONDS) -max_len=70000 -rss_limit_mb=4096 out/corpus

out out/san out/corpus:
	mkdir -p $@

clean:
	rm -rf out
