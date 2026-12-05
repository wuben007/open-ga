@echo off
setlocal
cd /d "%~dp0"

rem RG 取流网关 Windows 一键启动
rem 前置：本机已安装 Node.js 22+ 与 Edge（用于和目 CMCC-V1 接入）

set "RG_ANDMU_BRIDGE_ENABLED=1"
set "RG_ANDMU_BRIDGE_SCRIPT=%~dp0bridge\andmu-bridge\index.js"

rem RTSP 输出默认只绑本机；这里放开到局域网，供流媒体平台按
rem rtsp://<本机IP>:8554/<流名> 拉流（账号密码由程序首次启动时随机生成）。
set "RG_RTSP_BIND=0.0.0.0"
set "RG_RTSP_PORT=8554"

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
echo RTSP 输出: rtsp://本机IP:8554/^<流名^>（凭据见网页「流地址」）
echo 首次启动需在网页中设置管理员账号与凭据主密码。
echo 若外部平台拉不到流，请放行 Windows 防火墙的 8554/TCP 与 8555/UDP。
echo 按 Ctrl+C 停止服务。
echo.

start "" /min cmd /c "timeout /t 2 >nul & start http://localhost:8080"
rg.exe
