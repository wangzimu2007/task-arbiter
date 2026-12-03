' health-watchdog.vbs - silent launcher for v2 watchdog (T55)
' Derives repo root from this script location; log/state go to the user-writable
' LOCALAPPDATA\arbiter\logs (repo logs are T60 ACL-protected for interactive tasks).
Set fso = CreateObject("Scripting.FileSystemObject")
Set sh = CreateObject("WScript.Shell")
base = fso.GetParentFolderName(fso.GetParentFolderName(WScript.ScriptFullName))
logDir = sh.ExpandEnvironmentStrings("%LOCALAPPDATA%\arbiter\logs")
logPath = logDir & "\watchdog.log"
ps = "powershell.exe -NoProfile -ExecutionPolicy Bypass -File """ & base & "\scripts\watchdog.ps1"" -Once -LogPath """ & logPath & """"
sh.Run ps, 0, False
