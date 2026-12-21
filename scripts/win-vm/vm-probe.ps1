# Read-only probe for the end-to-end checks on the Windows test machine (scripts/win-vm/README.md). Run over ssh as the
# test administrator; it reads the console session through a scheduled task of the console user (interactive logon,
# highest run level, so that elevated windows can be read too) and prints one line per fact.
#
#   vm-probe.ps1 state                 the input desktop, the foreground window (process, integrity level, class), the
#                                      IME of the foreground window (open, conversion mode, keyboard layout), and the
#                                      Notepad windows with the code points of their text
#   vm-probe.ps1 events -Since TIME    the y2-remote lines of the Application event log since TIME (yyyy-MM-ddTHH:mm:ss)
#   vm-probe.ps1 cleanup -Since TIME   closes the windows of notepad, regedit and cmd started since TIME (only those)
#
# Nothing is typed or clicked; window titles are not printed (only Notepad's text, which the checks typed).
param([string]$Cmd = 'state', [string]$Since = '', [string]$Inner = '')
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$work = Join-Path $env:USERPROFILE 'y2work'
$out = Join-Path $work 'logs\probe.txt'

if ($Cmd -eq 'events') {
  $t = [datetime]::Parse($Since)
  Get-WinEvent -FilterHashtable @{ LogName = 'Application'; StartTime = $t } -ErrorAction SilentlyContinue |
    Where-Object { $_.ProviderName -like 'y2-remote*' } | Sort-Object TimeCreated |
    ForEach-Object { '{0} {1} {2}' -f $_.TimeCreated.ToString('HH:mm:ss.fff'), $_.ProviderName, ($_.Message -replace '\s+$', '') }
  return
}

if ($Cmd -eq 'cleanup') {
  $t = [datetime]::Parse($Since)
  $n = 0
  foreach ($p in Get-Process -Name notepad, regedit, cmd, mmc -ErrorAction SilentlyContinue) {
    if ($p.SessionId -ne 0 -and $p.StartTime -ge $t) {
      try { Stop-Process -Id $p.Id -Force; $n++ } catch { "cannot close $($p.Name) pid=$($p.Id): $($_.Exception.Message)" }
    }
  }
  "closed=$n"
  return
}

if ($Cmd -eq 'state' -and $Inner -ne 'run') {
  # run this file again inside the console session
  $console = (Get-CimInstance Win32_ComputerSystem).UserName
  if (-not $console) { 'console_user=none'; return }
  $name = 'y2-e2e-probe'
  if (Test-Path $out) { Remove-Item $out }
  # conhost --headless: no console window, so the probe does not take the foreground it reads
  $arg = "--headless powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$PSCommandPath`" state -Inner run"
  $action = New-ScheduledTaskAction -Execute 'conhost.exe' -Argument $arg
  $principal = New-ScheduledTaskPrincipal -UserId $console -LogonType Interactive -RunLevel Highest
  $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit (New-TimeSpan -Seconds 60) -AllowStartIfOnBatteries
  Register-ScheduledTask -TaskName $name -Action $action -Principal $principal -Settings $settings -Force | Out-Null
  try {
    Start-ScheduledTask -TaskName $name
    for ($i = 0; $i -lt 100; $i++) {
      Start-Sleep -Milliseconds 300
      if ((Get-ScheduledTask -TaskName $name).State -ne 'Running' -and (Test-Path $out)) { break }
    }
  } finally {
    Unregister-ScheduledTask -TaskName $name -Confirm:$false
  }
  "console_user=$console"
  if (Test-Path $out) { Get-Content $out -Encoding UTF8; Remove-Item $out } else { 'probe: no output' }
  return
}

# ---- inside the console session ----
function Out($s) { Add-Content -Path $out -Value $s -Encoding UTF8 }
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
using System.Text;
public static class Y2Probe {
  [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out int pid);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr h, StringBuilder s, int n);
  [DllImport("user32.dll")] static extern IntPtr GetKeyboardLayout(uint thread);
  [DllImport("user32.dll")] static extern IntPtr SendMessageTimeout(IntPtr h, uint msg, IntPtr w, IntPtr l, uint flags, uint ms, out IntPtr r);
  [DllImport("imm32.dll")] static extern IntPtr ImmGetDefaultIMEWnd(IntPtr h);
  [DllImport("user32.dll", SetLastError = true)] static extern IntPtr OpenInputDesktop(uint f, bool inherit, uint access);
  [DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Unicode)] static extern bool GetUserObjectInformation(IntPtr h, int i, StringBuilder b, int n, out int need);
  [DllImport("user32.dll")] static extern bool CloseDesktop(IntPtr h);
  [DllImport("kernel32.dll", SetLastError = true)] static extern IntPtr OpenProcess(uint a, bool i, int pid);
  [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
  [DllImport("advapi32.dll", SetLastError = true)] static extern bool OpenProcessToken(IntPtr p, uint a, out IntPtr t);
  [DllImport("advapi32.dll", SetLastError = true)] static extern bool GetTokenInformation(IntPtr t, int c, IntPtr b, int l, out int r);
  [DllImport("advapi32.dll")] static extern IntPtr GetSidSubAuthorityCount(IntPtr s);
  [DllImport("advapi32.dll")] static extern IntPtr GetSidSubAuthority(IntPtr s, uint n);

  [DllImport("user32.dll")] static extern short GetAsyncKeyState(int vk);
  // the modifier keys and mouse buttons the system holds down
  public static string Held() {
    var names = new[] { "lshift", "rshift", "lctrl", "rctrl", "lalt", "ralt", "lwin", "rwin", "lbutton", "rbutton" };
    var vks = new[] { 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5, 0x5B, 0x5C, 0x01, 0x02 };
    var held = new System.Collections.Generic.List<string>();
    for (int i = 0; i < vks.Length; i++) if ((GetAsyncKeyState(vks[i]) & 0x8000) != 0) held.Add(names[i]);
    return "held=" + (held.Count == 0 ? "none" : string.Join(",", held));
  }
  public static string InputDesktop() {
    IntPtr d = OpenInputDesktop(0, false, 0x0001);
    if (d == IntPtr.Zero) return "unreadable err=" + Marshal.GetLastWin32Error();
    try { var b = new StringBuilder(256); int n; GetUserObjectInformation(d, 2, b, 512, out n); return b.ToString(); }
    finally { CloseDesktop(d); }
  }
  public static string Integrity(int pid) {
    IntPtr p = OpenProcess(0x1000, false, pid);
    if (p == IntPtr.Zero) return "unknown";
    try {
      IntPtr t; if (!OpenProcessToken(p, 8, out t)) return "unknown";
      try {
        int n; GetTokenInformation(t, 25, IntPtr.Zero, 0, out n);
        IntPtr b = Marshal.AllocHGlobal(n);
        try {
          if (!GetTokenInformation(t, 25, b, n, out n)) return "unknown";
          IntPtr sid = Marshal.ReadIntPtr(b);
          int c = Marshal.ReadByte(GetSidSubAuthorityCount(sid));
          int rid = Marshal.ReadInt32(GetSidSubAuthority(sid, (uint)(c - 1)));
          return rid >= 0x4000 ? "system" : rid >= 0x3000 ? "high" : rid >= 0x2000 ? "medium" : "low";
        } finally { Marshal.FreeHGlobal(b); }
      } finally { CloseHandle(t); }
    } finally { CloseHandle(p); }
  }
  public static string Foreground() {
    IntPtr h = GetForegroundWindow();
    if (h == IntPtr.Zero) return "fg=none";
    int pid; uint tid = GetWindowThreadProcessId(h, out pid);
    var cls = new StringBuilder(256); GetClassName(h, cls, 256);
    string name = "?";
    try { name = System.Diagnostics.Process.GetProcessById(pid).ProcessName; } catch { }
    // the IME of the foreground window: WM_IME_CONTROL to its default IME window
    IntPtr ime = ImmGetDefaultIMEWnd(h), open, conv;
    string imeState = "ime=none";
    if (ime != IntPtr.Zero) {
      bool a = SendMessageTimeout(ime, 0x283, (IntPtr)5, IntPtr.Zero, 2, 500, out open) != IntPtr.Zero;
      bool b = SendMessageTimeout(ime, 0x283, (IntPtr)1, IntPtr.Zero, 2, 500, out conv) != IntPtr.Zero;
      imeState = a ? string.Format("ime_open={0} ime_conversion=0x{1:x}", open != IntPtr.Zero ? 1 : 0, b ? conv.ToInt64() : -1) : "ime=unreadable";
    }
    return string.Format("fg_process={0} fg_pid={1} fg_integrity={2} fg_class={3} {4} fg_layout=0x{5:x}",
      name, pid, Integrity(pid), cls.ToString().Replace(' ', '_'), imeState, GetKeyboardLayout(tid).ToInt64() & 0xffffffff);
  }
}
'@
Out ("input_desktop=" + [Y2Probe]::InputDesktop())
Out ([Y2Probe]::Foreground())
Out ([Y2Probe]::Held())
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$root = [Windows.Automation.AutomationElement]::RootElement
$cond = New-Object Windows.Automation.PropertyCondition([Windows.Automation.AutomationElement]::ClassNameProperty, 'Notepad')
$docCond = New-Object Windows.Automation.PropertyCondition([Windows.Automation.AutomationElement]::ControlTypeProperty, [Windows.Automation.ControlType]::Document)
$i = 0
foreach ($w in $root.FindAll([Windows.Automation.TreeScope]::Children, $cond)) {
  $i++
  $wpid = $w.Current.ProcessId
  $doc = $w.FindFirst([Windows.Automation.TreeScope]::Descendants, $docCond)
  if (-not $doc) { Out ("notepad {0} pid={1} integrity={2} text=unreadable" -f $i, $wpid, [Y2Probe]::Integrity($wpid)); continue }
  $t = $doc.GetCurrentPattern([Windows.Automation.TextPattern]::Pattern).DocumentRange.GetText(2000) -replace "`r", ''
  $units = ($t.ToCharArray() | ForEach-Object { ([int]$_).ToString('X4') }) -join ' '
  Out ("notepad {0} pid={1} integrity={2} chars={3} units={4}" -f $i, $wpid, [Y2Probe]::Integrity($wpid), $t.Length, $units)
}
Out "notepads=$i"
