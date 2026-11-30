' ab-run.vbs - silent launcher for the daily A/B comparison
Option Explicit
Dim fso, sh, root, py, logDir, logFile, d, cmd, rc
Set fso = CreateObject("Scripting.FileSystemObject")
Set sh = CreateObject("WScript.Shell")

root = "E:\task-arbiter-v2"
py = "D:\deepseek harness\resources\runtime\primary-runtime\dependencies\python\python.exe"
logDir = root & "\logs"
If Not fso.FolderExists(logDir) Then fso.CreateFolder logDir
d = Year(Now) & Right("0" & Month(Now), 2) & Right("0" & Day(Now), 2)
logFile = logDir & "\ab-" & d & ".log"

sh.Environment("PROCESS")("PYTHONIOENCODING") = "utf-8"
cmd = "cmd /c """"" & py & """ """ & root & "\scripts\ab_compare.py"" >> """ & logFile & """ 2>&1"""
rc = sh.Run(cmd, 0, True)

Dim f
Set f = fso.OpenTextFile(logFile, 8, True)
f.WriteLine "[" & Now & "] exit=" & rc
f.Close
WScript.Quit rc
