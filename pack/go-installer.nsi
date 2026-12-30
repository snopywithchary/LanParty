Unicode true
!ifndef TONGPIN_DRILL
!include "MUI2.nsh"
!endif
!include "x64.nsh"
!include "LogicLib.nsh"

!define NAME "同频 LAN 桌面版"
!ifdef TONGPIN_DRILL
; The isolated installer has no registry, shell folder or UI actions.
!define LOCATION "${TONGPIN_DRILL}\program"
!define SHORTCUTS "${TONGPIN_DRILL}\desktop"
!define MENU "${TONGPIN_DRILL}\menu"
!define RECORD "${TONGPIN_DRILL}\install.ini"
SilentInstall silent
SilentUnInstall silent
!else
!define SHORTCUTS "$DESKTOP"
!define MENU "$SMPROGRAMS"
!define KEY "Software\Microsoft\Windows\CurrentVersion\Uninstall\TongpinLANGo"
!define LOCATION "$LOCALAPPDATA\Programs\Tongpin-Go"
!endif
Name "${NAME}"
OutFile "${OUTPUT}"
InstallDir "${LOCATION}"
RequestExecutionLevel user
ManifestDPIAware true
SetCompressor /SOLID lzma
VIProductVersion "${VERSION}.0"
VIAddVersionKey /LANG=2052 "ProductName" "${NAME}"
VIAddVersionKey /LANG=2052 "ProductVersion" "${VERSION}"
VIAddVersionKey /LANG=2052 "FileVersion" "${VERSION}"
VIAddVersionKey /LANG=2052 "FileDescription" "${NAME} 安装程序"
VIAddVersionKey /LANG=2052 "LegalCopyright" "Tongpin LAN"
BrandingText "Tongpin LAN  ${VERSION}"
!ifndef TONGPIN_DRILL
!define MUI_ICON "${ICON}"
!define MUI_UNICON "${ICON}"
!define MUI_WELCOMEFINISHPAGE_BITMAP "welcome.bmp"
!define MUI_WELCOMEPAGE_TITLE "安装${NAME}"
!define MUI_WELCOMEPAGE_TEXT "仅为当前用户安装。需要 64 位 Windows 和 Microsoft Edge WebView2 运行时。$\r$\n$\r$\n本机不设置开机启动。请连接已部署的同频 Go 服务端。$\r$\n$\r$\n安装位置$\r$\n$INSTDIR$\r$\n$\r$\n升级时会先退出已安装的同频桌面版。"
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_RUN "$INSTDIR\Tongpin.exe"
!define MUI_FINISHPAGE_RUN_TEXT "打开${NAME}"
!insertmacro MUI_PAGE_FINISH
!define MUI_UNCONFIRMPAGE_TEXT_TOP "将退出本机桌面版并移除程序和快捷方式。保留本机账户、草稿及助手绑定，独立服务端继续运行。"
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"
!endif

!macro UserContext
!ifdef TONGPIN_DRILL
    ReadEnvStr $3 "TONGPIN_HOME"
    ReadEnvStr $4 "TEMP"
    ${If} $3 != "${TONGPIN_DRILL}\no-instance"
    ${OrIf} $4 != "${TONGPIN_DRILL}\temp"
    ${OrIf} ${FileExists} "$3"
    ${OrIfNot} ${FileExists} "${TONGPIN_DRILL}\active.marker"
        SetErrorLevel 2
        Abort
    ${EndIf}
!else
    SetShellVarContext current
    SetRegView 64
!endif
!macroend

!macro Register kind key value
!ifdef TONGPIN_DRILL
    WriteINIStr "${RECORD}" "Uninstall" "${key}" '${value}'
!else
    WriteReg${kind} HKCU "${KEY}" "${key}" '${value}'
!endif
!macroend

Function .onInit
    ${IfNot} ${RunningX64}
        MessageBox MB_OK|MB_ICONSTOP "需要 64 位 Windows。" /SD IDOK
        SetErrorLevel 1
        Abort
    ${EndIf}
    !insertmacro UserContext
    StrCpy $INSTDIR "${LOCATION}"
FunctionEnd

Function un.onInit
    !insertmacro UserContext
!ifdef TONGPIN_DRILL
    WriteINIStr "${RECORD}" "Drill" "Uninstaller" "$INSTDIR"
!endif
    ${If} $INSTDIR != "${LOCATION}"
        SetErrorLevel 1
        Abort
    ${EndIf}
FunctionEnd

!macro StopDesktop operation
!ifdef TONGPIN_DRILL
    ReadINIStr $0 "${RECORD}" "Uninstall" "InstallLocation"
!else
    ReadRegStr $0 HKCU "${KEY}" "InstallLocation"
!endif
    ${If} ${FileExists} "$INSTDIR\Tongpin.exe"
        ${If} $0 != $INSTDIR
            MessageBox MB_OK|MB_ICONSTOP "目录已包含其他桌面程序，请先核对安装目录。" /SD IDOK
            SetErrorLevel 1
            Abort
        ${EndIf}
        ClearErrors
        ExecWait '"$INSTDIR\Tongpin.exe" --quit' $1
        ${If} ${Errors}
        ${OrIf} $1 != 0
            MessageBox MB_OK|MB_ICONSTOP "无法退出桌面程序，请手动退出后重试。" /SD IDOK
            SetErrorLevel 1
            Abort
        ${EndIf}
        ; The quit request can complete before Windows releases the executable.
        ; A reader may allow writing but deny deletion. Both checks share
        ; the same finite wait. Send --quit only once.
        StrCpy $4 0
        ${Do}
            System::Call 'kernel32::CreateFileW(w "$INSTDIR\Tongpin.exe", i 0x40000000, i 7, p 0, i 3, i 0x80, p 0) p.r2'
            ${If} $2 != -1
                System::Call 'kernel32::CloseHandle(p r2)'
!if "${operation}" == "uninstall"
                ClearErrors
                Delete "$INSTDIR\Tongpin.exe"
!else
                ${ExitDo}
!endif
            ${EndIf}
!if "${operation}" == "uninstall"
            ${IfNot} ${FileExists} "$INSTDIR\Tongpin.exe"
                ${ExitDo}
            ${EndIf}
!endif
!ifdef TONGPIN_DRILL
            ; Do not signal the test lock holder until three retries have occurred.
            ${If} $4 >= 3
                WriteINIStr "${TONGPIN_DRILL}\wait.ini" "lock" "attempt" "$4"
            ${EndIf}
!endif
            ${If} $4 >= 100
!ifdef TONGPIN_DRILL
                WriteINIStr "${TONGPIN_DRILL}\${operation}-blocked.ini" "lock" "attempt" "$4"
!endif
                MessageBox MB_OK|MB_ICONSTOP "桌面程序仍被占用，请退出后重试。" /SD IDOK
                SetErrorLevel 1
                Abort
            ${EndIf}
            IntOp $4 $4 + 1
            Sleep 100
        ${Loop}
    ${EndIf}
!macroend

Section "Desktop"
    !insertmacro StopDesktop upgrade
    SetOutPath "$INSTDIR"
    SetOverwrite on
    File "${STAGE}\Tongpin.exe"
    File "${STAGE}\THIRD-PARTY.txt"
    File "${STAGE}\使用说明.txt"
    File "${STAGE}\LICENSE.txt"
    SetOutPath "$INSTDIR\acp"
    File "${STAGE}\acp\node.exe"
    File "${STAGE}\acp\codex-acp.mjs"
    SetOutPath "$INSTDIR"
    WriteUninstaller "$INSTDIR\Uninstall.exe"
    CreateShortcut "${SHORTCUTS}\${NAME}.lnk" "$INSTDIR\Tongpin.exe"
    CreateDirectory "${MENU}\${NAME}"
    CreateShortcut "${MENU}\${NAME}\${NAME}.lnk" "$INSTDIR\Tongpin.exe"
    CreateShortcut "${MENU}\${NAME}\退出同频.lnk" "$INSTDIR\Tongpin.exe" "--quit"
    CreateShortcut "${MENU}\${NAME}\卸载.lnk" "$INSTDIR\Uninstall.exe"
    !insertmacro Register Str "DisplayName" "${NAME}"
    !insertmacro Register Str "DisplayVersion" "${VERSION}"
    !insertmacro Register Str "DisplayIcon" "$INSTDIR\Tongpin.exe,0"
    !insertmacro Register Str "InstallLocation" "$INSTDIR"
    !insertmacro Register Str "UninstallString" '"$INSTDIR\Uninstall.exe"'
    !insertmacro Register Str "QuietUninstallString" '"$INSTDIR\Uninstall.exe" /S'
    !insertmacro Register DWORD "EstimatedSize" ${TOTALKB}
    !insertmacro Register DWORD "NoModify" 1
    !insertmacro Register DWORD "NoRepair" 1
SectionEnd

Section "Uninstall"
    SetOutPath "$TEMP"
    !insertmacro StopDesktop uninstall
    Delete "$INSTDIR\THIRD-PARTY.txt"
    Delete "$INSTDIR\使用说明.txt"
    Delete "$INSTDIR\LICENSE.txt"
    Delete "$INSTDIR\acp\node.exe"
    Delete "$INSTDIR\acp\codex-acp.mjs"
    RMDir "$INSTDIR\acp"
    Delete "${SHORTCUTS}\${NAME}.lnk"
    Delete "${MENU}\${NAME}\${NAME}.lnk"
    Delete "${MENU}\${NAME}\退出同频.lnk"
    Delete "${MENU}\${NAME}\卸载.lnk"
    RMDir "${MENU}\${NAME}"
    Delete "$INSTDIR\Uninstall.exe"
    RMDir "$INSTDIR"
!ifdef TONGPIN_DRILL
    DeleteINISec "${RECORD}" "Uninstall"
    WriteINIStr "${TONGPIN_DRILL}\uninstall-finished.ini" "result" "removed" "1"
!else
    DeleteRegKey HKCU "${KEY}"
!endif
SectionEnd
