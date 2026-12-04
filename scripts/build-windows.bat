@echo off
setlocal
cd /d "%~dp0.."

echo === RG Windows 单文件构建 ===

if not exist "bin" mkdir bin

echo [1/3] 检查 go2rtc 二进制...
if exist "bin\go2rtc.exe" (
  echo      已存在 bin\go2rtc.exe
) else (
  echo      未找到 go2rtc.exe，请从 GitHub Releases 下载并放到 bin\ 目录
  echo      https://github.com/AlexxIT/go2rtc/releases
  goto :eof
)

echo [2/3] 编译...
set "VERSION=%~1"
if "%VERSION%"=="" set "VERSION=dev"
set "ARCH=%~2"
if "%ARCH%"=="" set "ARCH=amd64"
set GOPROXY=https://goproxy.cn,direct
set GOSUMDB=sum.golang.google.cn
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=%ARCH%
go build -trimpath -ldflags="-s -w -X main.version=%VERSION%" -o rg.exe ./cmd/rg
if errorlevel 1 (
  echo      编译失败
  goto :eof
)

echo [3/3] 完成  版本: %VERSION%  架构: %ARCH%
for %%F in (rg.exe) do echo      rg.exe 大小: %%~zF 字节
echo.
echo 如需和目 CMCC-V1 接入，请连同 bridge\andmu-bridge 目录一起分发，
echo 并确保目标机器已安装 Node.js 22+ 与 Edge。
echo.
echo 运行: rg.exe
echo 数据目录: %%ProgramData%%\rg
endlocal
