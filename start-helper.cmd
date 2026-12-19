@echo off
chcp 65001 >nul
setlocal enabledelayedexpansion
title 成蹊电脑助手 (Cairn Desktop Assistant)

set "SCRIPT_DIR=%~dp0"
set "PS_SCRIPT=%SCRIPT_DIR%cairn-desktop-assistant.ps1"

if not exist "%PS_SCRIPT%" (
    echo [错误] 未找到核心脚本: %PS_SCRIPT%
    pause
    exit /b 1
)

:MENU
cls
echo ============================================================================
echo              成蹊电脑助手 (Cairn Desktop Assistant) v1.0.0
echo          零命令行 · 零抄 Token · 双击 1~2 次直达三端协同
echo ============================================================================
echo.
echo   [1] 一键连接成蹊路由器（推荐：网页点「允许」自动配好 Antigravity/Claude/Cursor + 上线协同）
echo   [2] 用 8 位配对码连接（兜底模式，形如 ABCD-EFGH）
echo   [3] 本机网络一键体检（只读零冲突）
echo   [0] 退出
echo.
set "CHOICE="
set /p "CHOICE=请选择操作 [1/2/3/0]（直接回车默认 1）: "

if "%CHOICE%"=="" set "CHOICE=1"
if "%CHOICE%"=="1" goto DO_CONNECT
if "%CHOICE%"=="2" goto DO_PAIR_CODE
if "%CHOICE%"=="3" goto DO_DOCTOR
if "%CHOICE%"=="0" goto END

echo.
echo 无效输入，请重新选择。
timeout /t 2 >nul
goto MENU

:DO_CONNECT
echo.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%PS_SCRIPT%" -Mode connect
echo.
pause
goto MENU

:DO_PAIR_CODE
echo.
set "PAIR_CODE="
set /p "PAIR_CODE=请输入成蹊路由器网页显示的 8 位配对码（如 ABCD-EFGH，大小写均可）: "
if "%PAIR_CODE%"=="" (
    echo [提示] 未输入配对码，已返回主菜单。
    pause
    goto MENU
)
echo.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%PS_SCRIPT%" -Mode connect -PairCode "%PAIR_CODE%"
echo.
pause
goto MENU

:DO_DOCTOR
echo.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%PS_SCRIPT%" -Mode doctor
echo.
pause
goto MENU

:END
endlocal
exit /b 0
