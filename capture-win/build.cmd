@echo off
rem Builds y2-wincap and its tests with MSVC (D7: compiler and linker hardening, AddressSanitizer, libFuzzer).
rem Usage (from capture-win\, on a machine with Visual Studio 2022 Build Tools; used by the CI windows job):
rem   build.cmd release   out\y2-wincap.exe and out\test-protocol.exe (hardened) and runs the tests
rem   build.cmd check     checks the hardening of out\y2-wincap.exe with dumpbin (after release)
rem   build.cmd asan      out\asan\test-protocol.exe under AddressSanitizer and runs it
rem   build.cmd fuzz      out\fuzz\fuzz-protocol.exe (libFuzzer + AddressSanitizer) and runs it for FUZZ_SECONDS (60)
setlocal

set "VSWHERE=%ProgramFiles(x86)%\Microsoft Visual Studio\Installer\vswhere.exe"
if not exist "%VSWHERE%" (
  echo vswhere.exe not found 1>&2
  exit /b 1
)
set "VSINSTALL="
for /f "usebackq tokens=*" %%i in (`"%VSWHERE%" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath`) do set "VSINSTALL=%%i"
if not defined VSINSTALL (
  echo no Visual Studio installation with the C++ x64 tools found 1>&2
  exit /b 1
)
call "%VSINSTALL%\VC\Auxiliary\Build\vcvars64.bat" >nul
if errorlevel 1 exit /b 1
if not defined FUZZ_SECONDS set FUZZ_SECONDS=60

rem Hardening (docs/HELPER-WINDOWS.md section 8): buffer security checks, Control Flow Guard, EH continuation metadata,
rem Spectre mitigations, SDL checks, all warnings as errors; ASLR with high entropy, DEP, CET shadow stack compatible.
rem Warnings from system headers (angle brackets) are not subject to /WX.
set CFLAGS=/nologo /std:c++17 /permissive- /W4 /WX /external:anglebrackets /external:W0 /EHsc /sdl /GS /guard:cf /guard:ehcont /Qspectre /O2 /MT /Zi /DUNICODE /D_UNICODE
set LDFLAGS=/DYNAMICBASE /HIGHENTROPYVA /NXCOMPAT /CETCOMPAT /guard:cf /guard:ehcont /DEBUG /OPT:REF /OPT:ICF
set LIBS=d3d11.lib dxgi.lib mfplat.lib mfuuid.lib strmiids.lib ole32.lib oleaut32.lib user32.lib
set SANFLAGS=/nologo /std:c++17 /permissive- /W4 /WX /external:anglebrackets /external:W0 /EHsc /Zi /Od /MD /fsanitize=address

if "%1"=="release" goto release
if "%1"=="check" goto check
if "%1"=="asan" goto asan
if "%1"=="fuzz" goto fuzz
echo usage: build.cmd release^|check^|asan^|fuzz 1>&2
exit /b 2

:release
if not exist out mkdir out
cl %CFLAGS% /Foout\ /Fdout\y2-wincap.pdb src\wincap_win.cpp src\protocol.cpp /Fe:out\y2-wincap.exe /link %LDFLAGS% %LIBS%
if errorlevel 1 exit /b 1
cl %CFLAGS% /Foout\ /Fdout\test-protocol.pdb tests\test_protocol.cpp src\protocol.cpp /Fe:out\test-protocol.exe /link %LDFLAGS%
if errorlevel 1 exit /b 1
out\test-protocol.exe
if errorlevel 1 exit /b 1
exit /b 0

:check
if not exist out\y2-wincap.exe (
  echo out\y2-wincap.exe not built 1>&2
  exit /b 1
)
dumpbin /nologo /headers out\y2-wincap.exe > out\headers.txt
if errorlevel 1 exit /b 1
dumpbin /nologo /loadconfig out\y2-wincap.exe > out\loadconfig.txt
if errorlevel 1 exit /b 1
set FAIL=0
for %%p in ("Dynamic base" "High Entropy Virtual Addresses" "NX compatible" "Guard" "CET compatible") do (
  findstr /I /C:%%p out\headers.txt >nul || (echo missing in the headers: %%~p 1>&2 & set FAIL=1)
)
for %%p in ("Security Cookie" "CF Instrumented" "EH Continuation") do (
  findstr /I /C:%%p out\loadconfig.txt >nul || (echo missing in the load config: %%~p 1>&2 & set FAIL=1)
)
if "%FAIL%"=="1" exit /b 1
echo hardening flags present: ASLR (high entropy), DEP, CFG, CET compatible, /GS cookie, EH continuation
exit /b 0

:asan
if not exist out\asan mkdir out\asan
cl %SANFLAGS% /Foout\asan\ /Fdout\asan\test-protocol.pdb tests\test_protocol.cpp src\protocol.cpp /Fe:out\asan\test-protocol.exe
if errorlevel 1 exit /b 1
out\asan\test-protocol.exe
if errorlevel 1 exit /b 1
exit /b 0

:fuzz
if not exist out\fuzz mkdir out\fuzz
if not exist out\fuzz\corpus mkdir out\fuzz\corpus
cl %SANFLAGS% /fsanitize=fuzzer /Foout\fuzz\ /Fdout\fuzz\fuzz-protocol.pdb fuzz\fuzz_protocol.cpp src\protocol.cpp /Fe:out\fuzz\fuzz-protocol.exe
if errorlevel 1 exit /b 1
out\fuzz\fuzz-protocol.exe -max_total_time=%FUZZ_SECONDS% -max_len=70000 -rss_limit_mb=4096 out\fuzz\corpus
if errorlevel 1 exit /b 1
exit /b 0
