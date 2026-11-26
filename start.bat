@echo off
chcp 65001 >nul 2>&1
setlocal enabledelayedexpansion
cd /d "%~dp0"

echo [rebench] Checking PostgreSQL on 127.0.0.1:5435 ...
powershell.exe -NoProfile -Command "if (-not (Test-NetConnection -ComputerName 127.0.0.1 -Port 5435 -InformationLevel Quiet)) { exit 1 }" >nul 2>&1
if errorlevel 1 (
    echo [rebench] Starting PostgreSQL container ^(rebench-pg^) in WSL2 Docker ...
    wsl -- bash -lc "docker start rebench-pg >/dev/null 2>&1 || docker run -d --name rebench-pg -e POSTGRES_USER=rebench -e POSTGRES_PASSWORD=rebench_pass -e POSTGRES_DB=rebench -p 127.0.0.1:5435:5432 postgres:16-alpine"
    ping -n 4 127.0.0.1 >nul 2>&1
)

if not exist "rebench.exe" (
    echo [rebench] rebench.exe not found, building now ...
    call build.bat
    if errorlevel 1 (
        echo [rebench] Build failed!
        pause
        exit /b 1
    )
)

echo [rebench] Starting ReBench Workbench at http://127.0.0.1:8787 ...
echo [rebench] Press Ctrl+C to stop.
"rebench.exe" -open %*
if errorlevel 1 (
    echo [rebench] Exited with code %ERRORLEVEL%
    pause
)
