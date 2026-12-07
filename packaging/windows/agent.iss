; Cockpit Agent Windows installer (Inno Setup 6)
;
; Artifact: cockpit-agent-setup-<version>.exe (nightly distribution name cockpit-agent-setup-nightly.exe;
;       deliberately distinct from the existing zip asset's `cockpit-agent-<goos>-<goarch>-nightly.*` naming,
;       so install.ps1 pulling a zip by architecture won't grab the installer)
;
; Build (the CI Build Agent Installer step has staged the payload into the stage\ directory):
;   ISCC.exe /DAppVersion=nightly /DStageDir=<abs>\stage /O<abs> packaging\windows\agent.iss
;
; Interactive install: after checking "Register Windows Service" the wizard asks for the Cockpit Server's WebSocket
;           address and optional Agent enrollment passphrase (if the service task is unchecked this page is skipped; you can
;           run `cockpit-agent.exe service install -server ... -secret ...` manually after install).
; Silent install: the service task is checked by default and must carry /SERVER="wss://..."; a secure-by-default
;           deployment should also carry /SECRET="...", whose value must match the Server's enrollment_secret.
;           with the SERVER defaulted the service install param validation fails and the installer exits non-zero.
; Acceptance: installs to Program Files, service Automatic + Running (auto-start at boot), Start-menu/
;       desktop shortcuts, control-panel uninstall entry; silent uninstall → service/files/shortcuts all cleared.
;       the round trip is walked through by nightly's Walkthrough step on a real Windows runner.

#ifndef AppVersion
  #define AppVersion "nightly"
#endif
#ifndef StageDir
  ; Local default: a repo-root-relative path (source file paths resolve relative to the directory of this .iss)
  #define StageDir "..\stage"
#endif

[Setup]
; AppId fixed GUID: repeated install/upgrade merges into a single uninstall entry (upgrade semantics)
AppId={{5D9C2A47-8B3E-4F6C-9A51-E7D04C8B21F3}
AppName=Cockpit Agent
AppVersion={#AppVersion}
AppPublisher=cuihairu
AppPublisherURL=https://github.com/cuihairu/cockpit
; Service registration needs admin (scm write); install to Program Files (x64 bit mode)
DefaultDirName={autopf}\Cockpit Agent
DefaultGroupName=Cockpit Agent
DisableProgramGroupPage=yes
; /SERVER=... /SECRET=... silent-install switches: {param:*} is a native Inno constant, no extra directive needed
SetupIconFile=agent.ico
UninstallDisplayName=Cockpit Agent
UninstallDisplayIcon={app}\cockpit-agent.exe
OutputBaseFilename=cockpit-agent-setup-{#AppVersion}
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
PrivilegesRequired=admin
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
; While upgrading, a service/process may be running: Restart Manager stops then restarts to avoid file locks
CloseApplications=yes
RestartApplications=yes

[Tasks]
Name: "service"; Description: "注册 Windows 服务并开机自启（推荐）"; GroupDescription: "服务化:"
Name: "desktopicon"; Description: "创建桌面快捷方式(&D)"; GroupDescription: "附加图标:"

[Files]
; Payload = the CI-staged agent runtime (cockpit-agent.exe)
Source: "{#StageDir}\*"; DestDir: "{app}"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{group}\Cockpit Agent"; Filename: "{app}\cockpit-agent.exe"; WorkingDir: "{app}"
; Uninstall entry (Start menu; control-panel/settings uninstall entries are auto-generated from Inno registry keys)
Name: "{group}\Uninstall Cockpit Agent"; Filename: "{uninstallexe}"
Name: "{autodesktop}\Cockpit Agent"; Filename: "{app}\cockpit-agent.exe"; WorkingDir: "{app}"; Tasks: desktopicon

[Run]
; Service registration/upgrade (agent-side subcommand: Automatic + auto-restart on failure + start immediately).
; The silent-install address comes from /SERVER; interactive install comes from the wizard connection page (ServerUrl routes)
Filename: "{app}\cockpit-agent.exe"; \
  Parameters: "service install -server ""{code:ServerUrl}"" -secret ""{code:AgentSecret}"""; \
  Tasks: service; Flags: runhidden

[UninstallRun]
; Runs before file deletion: stop the service and unregister (the agent side already includes wait-for-stop logic)
Filename: "{app}\cockpit-agent.exe"; Parameters: "service uninstall"; Flags: runhidden; RunOnceId: "CockpitAgentSvc"

[UninstallDelete]
; Service run logs and connection info are archived (ProgramData is outside {app}; uninstall cleans it up uniformly)
Type: filesandordirs; Name: "{commonappdata}\CockpitAgent"

[Code]
var
  ServerPage: TInputQueryWizardPage;

procedure InitializeWizard();
begin
  ServerPage := CreateInputQueryPage(wpSelectTasks,
    'Cockpit Server 连接', 'Agent 要连接到哪台 Cockpit Server？',
    '服务注册需要服务器地址（安装后可重跑安装包或手动执行 service install 变更）。');
  ServerPage.Add('WebSocket 地址（如 wss://cockpit.example.com/ws）:', False);
  ServerPage.Values[0] := ExpandConstant('{param:server}');
  ServerPage.Add('Agent 首次注册/认证口令（与 Server 的 enrollment_secret 相同）:', True);
  ServerPage.Values[1] := ExpandConstant('{param:secret}');
end;

function ShouldSkipPage(PageID: Integer): Boolean;
begin
  { skip the connection page when the service task is unchecked; never skip any other page }
  Result := (PageID = ServerPage.ID) and (not IsTaskSelected('service'));
end;

function NextButtonClick(CurPageID: Integer): Boolean;
begin
  Result := True;
  if CurPageID = ServerPage.ID then begin
    if Trim(ServerPage.Values[0]) = '' then begin
      MsgBox('服务注册需要填写 Cockpit Server 的 WebSocket 地址。', mbError, MB_OK);
      Result := False;
    end;
  end;
end;

function ServerUrl(Param: String): String;
var
  Url: String;
begin
  { silent install does not go through the wizard page: read from the /SERVER command-line switch; interactive install reads the wizard input }
  if WizardSilent() then
    Url := Trim(ExpandConstant('{param:server}'))
  else
    Url := Trim(ServerPage.Values[0]);
  { only invoked when the service task is selected: this fallback turns "no address given"
    into an explicit failure (silent mode logs it, interactive mode raises an error) instead of letting
    service install fail at validation with an empty -server }
  if Url = '' then
    RaiseException(
      '服务注册需要 Cockpit Server 的 WebSocket 地址。' + #13#10 +
      '静默安装请加：/SERVER="wss://cockpit.example.com/ws"');
  Result := Url;
end;

function AgentSecret(Param: String): String;
begin
  { silent install reads /SECRET; interactive install takes the passphrase input box on the same connection page }
  if WizardSilent() then
    Result := Trim(ExpandConstant('{param:secret}'))
  else
    Result := Trim(ServerPage.Values[1]);
end;
