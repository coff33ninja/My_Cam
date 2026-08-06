; installer/installer.iss -- MyCam Windows installer (Inno Setup 6).
;
; Installs the PC companion (mycam.exe) plus the two native virtual-camera
; backends and registers them machine-wide:
;   * DirectShow filter  -- mycamfilter.ax (HKLM mirror; regsvr32 writes per-user)
;   * Media Foundation   -- mycamsource.dll + MFCreateVirtualCamera device
; The MF virtual camera requires the Camera Frame Server service, which is
; started if it is not already running.
;
; Compile with:  powershell -File scripts\build-installer.ps1
; Requires Inno Setup 6:  winget install JRSoftware.InnoSetup
;
; The installer must run elevated (PrivilegesRequired=admin): registration is
; machine-wide (HKLM) and Program Files is the default location.

#define MyAppName "MyCam"
#define MyAppVersion "0.1.0"
#define MyAppPublisher "MyCam"
#define MyAppExeName "mycam.exe"

; DirectShow filter CLSID + the DirectShow video-capture-device category live as
; Pascal constants in the [Code] section below (see the note above
; MirrorDShowRegistration for why they are not #defines).


[Setup]
AppId={{F1C7E620-9A2B-4C3D-8E4F-5A6B7C8D9E0F}
AppName={#MyAppName}
AppVersion={#MyAppVersion}
AppPublisher={#MyAppPublisher}
DefaultDirName={autopf}\MyCam
DefaultGroupName=MyCam
DisableProgramGroupPage=yes
PrivilegesRequired=admin
ArchitecturesInstallIn64BitMode=x64compatible
ArchitecturesAllowed=x64compatible
MinVersion=10.0.17763
OutputDir=..\bin
OutputBaseFilename=MyCamSetup
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
UninstallDisplayIcon={app}\{#MyAppExeName}
VersionInfoVersion={#MyAppVersion}

[Tasks]
Name: "desktopicon"; Description: "Create a &desktop shortcut"; GroupDescription: "Additional icons:"

[Files]
Source: "..\bin\mycam.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\vcam-filter\build\mycamfilter.ax"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\vcam-mf\build\mycamsource.dll"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\vcam-mf\build\vcam-register.exe"; DestDir: "{app}"; Flags: ignoreversion

; Machine-wide (HKLM) mirror of the DirectShow filter registration. regsvr32
; below writes only the per-user copy (the filter's DllRegisterServer uses
; HKCR, which always maps writes to HKCU\Software\Classes, even when elevated),
; so the machine-wide classes are mirrored here. This is done from [Code]
; (not [Registry]) because Inno's constant parser mangles literal "{GUID}"
; subkey names -- the error it raises tells you to escape "{" as "{{", but
; that then produces malformed keys. [Code] strings bypass the parser.
[Code]
const
  DSClsid = '{6E0A3B2C-8D41-4F7A-9C5B-1E2F3A4B5C6D}';
  DSCategory = '{860BB310-5D01-11D0-BD3B-00A0C911CE86}';

procedure MirrorDShowRegistration;
var
  Key: string;
begin
  Key := 'SOFTWARE\Classes\CLSID\' + DSClsid;
  RegWriteStringValue(HKEY_LOCAL_MACHINE, Key, 'FriendlyName', 'MyCam Camera');
  RegWriteStringValue(HKEY_LOCAL_MACHINE, Key + '\InprocServer32', '',
    ExpandConstant('{app}') + '\mycamfilter.ax');
  RegWriteStringValue(HKEY_LOCAL_MACHINE, Key + '\InprocServer32',
    'ThreadingModel', 'Both');
  Key := 'SOFTWARE\Classes\CLSID\' + DSCategory + '\Instance\' + DSClsid;
  RegWriteStringValue(HKEY_LOCAL_MACHINE, Key, 'CLSID', DSClsid);
  RegWriteStringValue(HKEY_LOCAL_MACHINE, Key, 'FriendlyName', 'MyCam Camera');
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
    MirrorDShowRegistration;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usUninstall then
  begin
    RegDeleteKeyIncludingSubkeys(HKEY_LOCAL_MACHINE,
      'SOFTWARE\Classes\CLSID\' + DSClsid);
    RegDeleteKeyIncludingSubkeys(HKEY_LOCAL_MACHINE,
      'SOFTWARE\Classes\CLSID\' + DSCategory + '\Instance\' + DSClsid);
  end;
end;

[Icons]
Name: "{autoprograms}\MyCam"; Filename: "{app}\{#MyAppExeName}"; Comment: "MyCam wireless camera bridge"
Name: "{autodesktop}\MyCam"; Filename: "{app}\{#MyAppExeName}"; Comment: "MyCam wireless camera bridge"; Tasks: desktopicon

; Order matters: FrameServer must be running before the virtual camera device is
; created, and both DLLs are registered before vcam-register.exe runs.
; Best-effort service start is wrapped so it always exits 0 (idempotent).
[Run]
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -Command ""Start-Service FrameServer -ErrorAction SilentlyContinue; Start-Service FrameServerMonitor -ErrorAction SilentlyContinue"""; StatusMsg: "Starting Camera Frame Server..."; Flags: runhidden
Filename: "{sys}\regsvr32.exe"; Parameters: "/s ""{app}\mycamfilter.ax"""; StatusMsg: "Registering DirectShow filter..."; Flags: runhidden
Filename: "{sys}\regsvr32.exe"; Parameters: "/s ""{app}\mycamsource.dll"""; StatusMsg: "Registering Media Foundation source..."; Flags: runhidden
Filename: "{app}\vcam-register.exe"; Parameters: ""; StatusMsg: "Creating MyCam virtual camera device..."; Flags: runhidden

; Reverse of [Run]: remove the MF device, unregister both DLLs (before the files
; are deleted -- [UninstallRun] runs first), then stop FrameServer so it
; releases the source DLL mapping and the files delete cleanly. [Registry] then
; clears the HKLM DirectShow mirror. Best-effort: the whole cleanup exits 0.
[UninstallRun]
Filename: "{sys}\WindowsPowerShell\v1.0\powershell.exe"; Parameters: "-NoProfile -Command ""& '{app}\vcam-register.exe' -remove; & regsvr32 /s /u '{app}\mycamfilter.ax'; & regsvr32 /s /u '{app}\mycamsource.dll'; & sc.exe stop FrameServer; & sc.exe stop FrameServerMonitor; exit 0"""; StatusMsg: "Removing MyCam virtual camera..."; Flags: runhidden; RunOnceId: "RemoveMyCamDeviceAndServices"
