@echo off
chcp 65001 >nul
setlocal
set "SCRIPT_DIR=%~dp0"
set "EXE_PATH=%SCRIPT_DIR%dist\CairnHelper.exe"

if not exist "%EXE_PATH%" (
    echo [提示] 未找到 %EXE_PATH%，请先运行 .\scripts\release_pure_desktop.ps1 -DryRun 编译生成。
    pause
    exit /b 1
)

start "" "%EXE_PATH%" %*
endlocal
exit /b 0
