@echo off
setlocal
title Harness + Langfuse One-Click Start

REM Copy this file to Desktop and double-click to start everything.
REM Default: REAL LLM via config.local.json / TOKEN_HUB_APIKEY.
REM Optional: set USE_FAKE=1 for the offline fake provider.
REM Optional: set NO_OPEN_BROWSER=1 to skip opening browser tabs.

set "PROJECT_WIN=D:\workspace\project\go\src\github.com\zouyilin0911\ai_agent"
set "PROJECT_WSL=/mnt/d/workspace/project/go/src/github.com/zouyilin0911/ai_agent"
set "WEB_DIR=%PROJECT_WIN%\client\web"
set "DAEMON_BIN=%PROJECT_WSL%/runlog/ai-agent/var/harnessd-live"
set "WEB_URL=http://127.0.0.1:5173/?transport=ws"
set "LF_URL=http://localhost:3100/project/harness-local/traces"
set "FAKE_FLAG="
if /i "%USE_FAKE%"=="1" set "FAKE_FLAG=-fake"

echo === Harness + Langfuse one-click start ===
echo.

REM 1. Allow Windows to reach WSL daemon on TCP 19380
netsh advfirewall firewall show rule name="WSL harnessd 19380" >nul 2>&1
if errorlevel 1 (
  echo [1/5] Adding firewall rule for TCP 19380...
  netsh advfirewall firewall add rule name="WSL harnessd 19380" dir=in action=allow protocol=TCP localport=19380 profile=private,domain >nul 2>&1
  if errorlevel 1 echo       WARNING: rule not added; run as admin if 19380 is unreachable.
) else (
  echo [1/5] Firewall rule OK.
)

REM 2. Langfuse stack in WSL Docker
call :port 3100
if not errorlevel 1 (
  echo [2/5] Langfuse already running on :3100.
) else (
  echo [2/5] Starting Langfuse in WSL Docker...
  wsl -e bash -lc "cd '%PROJECT_WSL%/deploy/langfuse' && docker compose --env-file .env up -d"
  for /L %%i in (1,1,30) do (
    wsl -e bash -lc "curl -sf --max-time 2 http://127.0.0.1:3100/api/public/health" >nul 2>&1
    if not errorlevel 1 goto :lf_ready
    timeout /t 2 /nobreak >nul
  )
  echo       WARNING: Langfuse health check timed out; check: wsl -e bash -lc "cd %PROJECT_WSL%/deploy/langfuse ^&^& docker compose logs langfuse-web"
)
:lf_ready

REM 3. Build and start harnessd inside WSL
call :port 19380
if not errorlevel 1 (
  echo [3/5] harnessd already listening on :19380.
) else (
  if not "%FAKE_FLAG%"=="-fake" (
    call :has_key
    if errorlevel 1 (
      echo       WARNING: no LLM API key found; real model calls will fail.
      echo       Set llm.api_key in %PROJECT_WIN%\config.local.json
      echo       or export TOKEN_HUB_APIKEY in WSL ~/.config/ai-agent/env
    )
  )
  echo [3/5] Building harnessd...
  wsl -e bash -lc "cd '%PROJECT_WSL%' && '/usr/local/go/bin/go' build -o '%DAEMON_BIN%' ./cmd/harnessd"
  if exist "%PROJECT_WIN%\runlog\ai-agent\var\harnessd-live" (
    del /f /q "%PROJECT_WIN%\runlog\ai-agent\var\harnessd.pid" >nul 2>&1
    echo       Starting harnessd in a new window...
    start "harnessd (WSL)" wsl -e bash -lc "cd '%PROJECT_WSL%' && export LANGFUSE_ENABLED=true && export LANGFUSE_ENDPOINT=http://127.0.0.1:3100/api/public/otel/v1/traces && export LANGFUSE_PUBLIC_KEY=pk-lf-local-dev && export LANGFUSE_SECRET_KEY=sk-lf-local-dev && exec '%DAEMON_BIN%' %FAKE_FLAG% -idle-timeout 0 -addr 0.0.0.0:19380 -config '%PROJECT_WSL%/config.local.json' -data-dir '%PROJECT_WSL%/runlog/ai-agent/var' -dir '%PROJECT_WSL%'"
    for /L %%i in (1,1,20) do (
      call :port 19380
      if not errorlevel 1 goto :daemon_ready
      timeout /t 1 /nobreak >nul
    )
    echo       WARNING: harnessd did not become ready; check the "harnessd (WSL)" window.
  ) else (
    echo       ERROR: build failed; see above.
  )
)
:daemon_ready

REM 4. Start harness web UI (Vite)
call :port 5173
if not errorlevel 1 (
  echo [4/5] Web UI already running on :5173.
) else (
  echo [4/5] Starting Web UI in a new window...
  start "harness-web" /D "%WEB_DIR%" cmd /c "npm run dev"
  for /L %%i in (1,1,20) do (
    call :port 5173
    if not errorlevel 1 goto :web_ready
    timeout /t 1 /nobreak >nul
  )
  echo       WARNING: Web UI did not become ready; check the "harness-web" window.
)
:web_ready

REM 5. Open both pages
echo [5/5] Ready.
echo.
echo   Web UI   : %WEB_URL%
echo   Langfuse : %LF_URL%
echo   Login    : dev@local.test / devpassword
echo.
if /i not "%NO_OPEN_BROWSER%"=="1" (
  start "" "%WEB_URL%"
  start "" "%LF_URL%"
)
pause
exit /b 0

:port
powershell -NoProfile -Command "try { $c = New-Object System.Net.Sockets.TcpClient('127.0.0.1', %1); $c.Close(); exit 0 } catch { exit 1 }" >nul 2>&1
exit /b %errorlevel%

:has_key
wsl -e bash -lc "test -n \"$TOKEN_HUB_APIKEY\" || grep -qE '^export TOKEN_HUB_APIKEY=.+' ~/.config/ai-agent/env || grep -qE '\"api_key\": \"[^\"]' '%PROJECT_WSL%/config.local.json'" >nul 2>&1
if not errorlevel 1 exit /b 0
exit /b 1
