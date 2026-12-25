param($file)
Add-Type 'using System; using System.Runtime.InteropServices; public class W { [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow(); [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint p); }'
for ($i = 0; $i -lt 90; $i++) {
  $p = 0; [void][W]::GetWindowThreadProcessId([W]::GetForegroundWindow(), [ref]$p)
  "front $((Get-Process -Id $p -ErrorAction SilentlyContinue).Name) $p" | Out-File -Append -Encoding utf8 $file
  Get-Process | Where-Object { $_.MainWindowHandle -ne 0 } | ForEach-Object { "window $($_.Name) $($_.MainWindowTitle)" } | Out-File -Append -Encoding utf8 $file
  Get-CimInstance Win32_Process -Filter "name='msedgewebview2.exe' or name='Pairwren.exe' or name='msedge.exe' or name='chrome.exe'" | ForEach-Object { "process $($_.Name) $($_.CommandLine)" } | Out-File -Append -Encoding utf8 $file
  Start-Sleep -Milliseconds 250
}
