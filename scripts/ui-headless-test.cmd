@echo off
rem ui-headless-test.cmd - thin wrapper for ui-headless-test.ps1 (%~dp0 based, no hardcoded path).
rem usage: -List / -Scenario <name> / -KeepScreenshots / -OutDir <dir>
setlocal
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0ui-headless-test.ps1" %*
exit /b %ERRORLEVEL%
