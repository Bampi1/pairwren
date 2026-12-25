param($dir, $seconds)
Add-Type -AssemblyName System.Windows.Forms, System.Drawing
Add-Type -TypeDefinition @'
using System; using System.Text; using System.Collections.Generic; using System.Runtime.InteropServices;
public class Win {
  delegate bool P(IntPtr h, IntPtr l);
  [DllImport("user32.dll")] static extern bool EnumWindows(P p, IntPtr l);
  [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr h);
  [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint p);
  [DllImport("user32.dll", CharSet=CharSet.Unicode)] static extern int GetClassName(IntPtr h, StringBuilder s, int n);
  [DllImport("user32.dll", CharSet=CharSet.Unicode)] static extern int GetWindowText(IntPtr h, StringBuilder s, int n);
  [StructLayout(LayoutKind.Sequential)] public struct R { public int l,t,r,b; }
  [DllImport("user32.dll")] static extern bool GetWindowRect(IntPtr h, out R r);
  [DllImport("user32.dll")] static extern int GetWindowLong(IntPtr h, int i);
  [DllImport("user32.dll")] static extern IntPtr GetWindow(IntPtr h, uint c);
  [DllImport("dwmapi.dll")] static extern int DwmGetWindowAttribute(IntPtr h, int a, out int v, int n);
  [StructLayout(LayoutKind.Sequential)] public struct PT { public int x,y; }
  [DllImport("user32.dll")] static extern IntPtr WindowFromPoint(PT p);
  [DllImport("user32.dll")] static extern IntPtr GetAncestor(IntPtr h, uint f);
  [DllImport("user32.dll")] static extern IntPtr GetForegroundWindow();
  static string Who(IntPtr h) { h = GetAncestor(h, 2); uint p; GetWindowThreadProcessId(h, out p); var c = new StringBuilder(200); GetClassName(h, c, 200); string n = "?"; try { n = System.Diagnostics.Process.GetProcessById((int)p).ProcessName; } catch {} return n + " " + p + " class=" + c; }
  public static List<string> All() {
    var o = new List<string>();
    o.Add("CLICK at 300,200 goes to " + Who(WindowFromPoint(new PT { x = 300, y = 200 }))); o.Add("FRONT is " + Who(GetForegroundWindow()));
    EnumWindows((h, l) => {
      uint p; GetWindowThreadProcessId(h, out p); string n = "?"; try { n = System.Diagnostics.Process.GetProcessById((int)p).ProcessName; } catch {}
      bool v = IsWindowVisible(h); if (!v && !System.Text.RegularExpressions.Regex.IsMatch(n, "airwren|msedge|chrome")) return true;
      var c = new StringBuilder(200); GetClassName(h, c, 200); var t = new StringBuilder(200); GetWindowText(h, t, 200);
      R r; GetWindowRect(h, out r); int k; DwmGetWindowAttribute(h, 14, out k, 4);
      o.Add((v ? "VISIBLE " : "hidden  ") + n + " " + p + " class=" + c + " title=" + t + " at " + r.l + "," + r.t + " size " + (r.r - r.l) + "x" + (r.b - r.t) + " cloaked=" + k + " style=" + GetWindowLong(h, -16).ToString("X8") + " ex=" + GetWindowLong(h, -20).ToString("X8") + " owner=" + GetWindow(h, 4));
      return true;
    }, IntPtr.Zero);
    return o;
  }
}
'@
New-Item -ItemType Directory -Force $dir | Out-Null
$b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
$end = (Get-Date).AddSeconds($seconds); $n = 0; $last = @{}
$jpg = [System.Drawing.Imaging.ImageCodecInfo]::GetImageEncoders() | Where-Object { $_.MimeType -eq 'image/jpeg' }
while ((Get-Date) -lt $end) {
  $at = Get-Date -Format 'HH:mm:ss.f'
  $now = @{}; [Win]::All() | ForEach-Object { $now[$_] = 1 }
  $now.Keys | Where-Object { -not $last[$_] } | Sort-Object | ForEach-Object { "$at + $_" } | Out-File -Append -Encoding utf8 "$dir\windows.txt"
  $last.Keys | Where-Object { -not $now[$_] } | Sort-Object | ForEach-Object { "$at - $_" } | Out-File -Append -Encoding utf8 "$dir\windows.txt"
  $last = $now
  $i = New-Object System.Drawing.Bitmap $b.Width, $b.Height; $g = [System.Drawing.Graphics]::FromImage($i)
  $g.CopyFromScreen($b.Location, [System.Drawing.Point]::Empty, $b.Size)
  $s = New-Object System.Drawing.Bitmap $i, 960, 540; $s.Save(("$dir\{0:d3}-{1}.jpg" -f $n, $at.Replace(':', '')), [System.Drawing.Imaging.ImageFormat]::Jpeg); $s.Dispose(); $g.Dispose(); $i.Dispose()
  $n++; Start-Sleep -Milliseconds 150
}
