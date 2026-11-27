@echo off
chcp 65001 >nul 2>&1
setlocal
cd /d "%~dp0"

echo [1/3] Building Next.js static frontend (web\out) ...
pushd web
call npm run build
if errorlevel 1 (
    popd
    exit /b 1
)
popd

echo [2/3] Syncing web\out -^> webui\dist for single-binary embed ...
powershell.exe -NoProfile -Command "Remove-Item -LiteralPath 'webui\dist' -Recurse -Force -ErrorAction SilentlyContinue; Copy-Item -LiteralPath 'web\out' -Destination 'webui\dist' -Recurse -Force; New-Item -ItemType File -Force -Path 'webui\dist\.gitkeep' | Out-Null"
if errorlevel 1 exit /b 1

echo [3/3] Compiling rebench.exe (embedded UI) ...
go build -ldflags="-s -w" -o rebench.exe ./cmd/rebench
if errorlevel 1 exit /b 1

echo [+] Build complete: %CD%\rebench.exe
