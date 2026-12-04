@echo off
setlocal
cd /d "%~dp0"

rem RG 取流网关 Windows 一键启动
rem 前置：本机已安装 Node.js 22+ 与 Edge（用于和目 CMCC-V1 接入）

set "RG_ANDMU_BRIDGE_ENABLED=1"
set "RG_ANDMU_BRIDGE_SCRIPT=%~dp0bridge\andmu-bridge\index.js"

if not exist "rg.exe" (
  echo [错误] 未找到 rg.exe，请在发布包解压目录中运行本脚本。
  pause
  exit /b 1
)
if not exist "%RG_ANDMU_BRIDGE_SCRIPT%" (
  echo [提示] 未找到 andmu-bridge，和目接入将不可用。
  set "RG_ANDMU_BRIDGE_ENABLED=0"
)

echo 管理面: http://localhost:8080
echo 首次启动需在网页中设置管理员账号与凭据主密码。
echo 按 Ctrl+C 停止服务。
echo.

start "" /min cmd /c "timeout /t 2 >nul & start http://localhost:8080"
rg.exe
