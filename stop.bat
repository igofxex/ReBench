@echo off
chcp 65001 >nul 2>&1
echo [rebench] Stopping rebench.exe ...
taskkill /IM rebench.exe /F >nul 2>&1
if errorlevel 1 (
    echo [rebench] rebench.exe is not running.
) else (
    echo [rebench] Stopped.
)
