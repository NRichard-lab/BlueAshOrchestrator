; Keep allowToChangeInstallationDirectory in maker-nsis.ts. This include only
; ties app-data and the worker workspace root to the folder the user picked.
;
; Layout under $INSTDIR:
;   ao-home.json  — marker the packaged app reads before ready
;   data\         — AO_DATA_DIR (SQLite, worktrees, artifacts); hidden
;   electron\     — Chromium userData; hidden
;
; Those three are user state. Rules this file keeps:
;   * The uninstaller never moves, renames or deletes them. It removes the other
;     entries of $INSTDIR one by one, so a cross-volume %TEMP%, a locked file or
;     an interrupted run cannot reach user state. Every upgrade runs the previous
;     version's uninstaller, so this is the upgrade path too.
;   * The installer never overwrites an existing ao-home.json: Settings can point
;     it at a storage location the user chose.
;   * Releases before this one stashed state in %TEMP% and then ran
;     `RMDir /r $INSTDIR` without checking the stash. That uninstaller cannot be
;     patched after the fact, so before running it the installer moves state to
;     a sibling folder on the same volume and moves it back afterwards. If the
;     move fails, setup stops before the old uninstaller runs.

!include LogicLib.nsh

; The template only declares these when customCheckAppRunning is not defined.
!include "getProcessInfo.nsh"
Var pid

!define BA_STASH_SUFFIX "-preserved-state"

; ---- helpers; $R9 = install folder, $R8 = its stash, $R7 = first error ("" = ok)

!macro baStashConflict NAME
  ${If} ${FileExists} "$R9\${NAME}"
  ${AndIf} ${FileExists} "$R8\${NAME}"
    StrCpy $R7 "An earlier setup run left saved app state at $R8\${NAME}, and $R9\${NAME} also exists. Setup will not choose between them or overwrite either one."
  ${EndIf}
!macroend

!macro baMoveAside NAME
  ${If} $R7 == ""
  ${AndIf} ${FileExists} "$R9\${NAME}"
    CreateDirectory "$R8"
    ClearErrors
    Rename "$R9\${NAME}" "$R8\${NAME}"
    ${If} ${Errors}
      StrCpy $R7 "Setup could not protect $R9\${NAME} before removing the previous version. A program is probably still using a file or folder inside it."
    ${EndIf}
  ${EndIf}
!macroend

!macro baMoveBack NAME
  ${If} ${FileExists} "$R8\${NAME}"
    ${If} ${FileExists} "$R9\${NAME}"
      StrCpy $R7 "Saved app state is at $R8\${NAME}, but $R9\${NAME} also exists. Setup will not choose between them or overwrite either one."
    ${Else}
      CreateDirectory "$R9"
      ClearErrors
      Rename "$R8\${NAME}" "$R9\${NAME}"
      ${If} ${Errors}
        StrCpy $R7 "Setup could not move $R8\${NAME} back to $R9\${NAME}. Your app state is intact at $R8."
      ${EndIf}
    ${EndIf}
  ${EndIf}
!macroend

!macro baGuardRoot ROOT SLOT
  ReadRegStr $R1 ${ROOT} "${UNINSTALL_REGISTRY_KEY}" "UninstallString"
  !ifdef UNINSTALL_REGISTRY_KEY_2
    ${If} $R1 == ""
      ReadRegStr $R1 ${ROOT} "${UNINSTALL_REGISTRY_KEY_2}" "UninstallString"
    ${EndIf}
  !endif
  ReadRegStr $R2 ${ROOT} "${INSTALL_REGISTRY_KEY}" "InstallLocation"
  ReadRegStr $R3 ${ROOT} "${INSTALL_REGISTRY_KEY}" "PreservesState"
  ; No uninstaller means nothing will run; "1" means that uninstaller already leaves state alone.
  ${If} $R1 != ""
  ${AndIf} $R3 != "1"
    ${If} $R2 == ""
      ; Same fallback the template uses to find the old install folder.
      Push $R1
      Call GetInQuotes
      Call GetFileParent
      Pop $R2
    ${EndIf}
    StrCpy $R3 $R2 1 -1
    ${If} $R3 == "\"
      StrCpy $R2 $R2 -1
    ${EndIf}
    ${If} $R2 != ""
    ${AndIf} $R2 != $baOldDir1
      Push $R2
      Call baStashState
      Pop $baMessage
      ${If} $baMessage != ""
        Call baAbortSetup
      ${EndIf}
      StrCpy ${SLOT} $R2
    ${EndIf}
  ${EndIf}
!macroend

!macro baAfterOldUninstall SLOT
  ; Capture the old uninstaller's outcome before the restore clobbers it.
  StrCpy $baUninstallFailedToStart "0"
  ${If} ${Errors}
    StrCpy $baUninstallFailedToStart "1"
  ${EndIf}
  StrCpy $baUninstallCode $R0
  ${If} ${SLOT} != ""
    Push ${SLOT}
    Call baRestoreState
    Pop $baMessage
    StrCpy ${SLOT} ""
    ${If} $baMessage != ""
      Call baAbortSetup
    ${EndIf}
  ${EndIf}
  ; Same outcome handling as the template's default.
  ${If} $baUninstallFailedToStart == "1"
    DetailPrint `Uninstall was not successful. Not able to launch uninstaller!`
  ${ElseIf} $baUninstallCode != 0
    MessageBox MB_OK|MB_ICONEXCLAMATION "$(uninstallFailed): $baUninstallCode" /SD IDOK
    DetailPrint `Uninstall was not successful. Uninstaller error code: $baUninstallCode.`
    SetErrorLevel 2
    Quit
  ${EndIf}
!macroend

; ---- functions (customHeader runs after the template has defined its registry keys)

!macro customHeader
  !ifndef BUILD_UNINSTALLER
    Var baOldDir1
    Var baOldDir2
    Var baMessage
    Var baGuardDone
    Var baUninstallFailedToStart
    Var baUninstallCode

    ; Push <install folder>; Call; Pop <"" or error>. Moves state to the sibling stash, all or nothing.
    Function baStashState
      Exch $R9
      Push $R8
      Push $R7
      StrCpy $R8 "$R9${BA_STASH_SUFFIX}"
      StrCpy $R7 ""
      !insertmacro baStashConflict "data"
      !insertmacro baStashConflict "electron"
      !insertmacro baStashConflict "ao-home.json"
      ${If} $R7 == ""
        !insertmacro baMoveAside "data"
        !insertmacro baMoveAside "electron"
        !insertmacro baMoveAside "ao-home.json"
        ${If} $R7 != ""
          ; Put back whatever already moved, and report the original failure.
          Push $R7
          StrCpy $R7 ""
          !insertmacro baMoveBack "data"
          !insertmacro baMoveBack "electron"
          !insertmacro baMoveBack "ao-home.json"
          RMDir "$R8"
          Pop $R7
        ${ElseIf} ${FileExists} "$R8\*.*"
          FileOpen $R9 "$R8\README.txt" w
          FileWrite $R9 "${PRODUCT_NAME} setup moved your app state here while it removed the previous version.$\r$\n"
          FileWrite $R9 "Setup moves it back by itself. If this folder is still here after setup has ended,$\r$\n"
          FileWrite $R9 "run setup again and install to the same folder as before, or move the contents back$\r$\n"
          FileWrite $R9 "into the install folder next to this one. Do not delete it: it holds your data.$\r$\n"
          FileClose $R9
        ${EndIf}
      ${EndIf}
      StrCpy $R9 $R7
      Pop $R7
      Pop $R8
      Exch $R9
    FunctionEnd

    ; Push <install folder>; Call; Pop <"" or error>. Moves stashed state back; never overwrites.
    Function baRestoreState
      Exch $R9
      Push $R8
      Push $R7
      StrCpy $R8 "$R9${BA_STASH_SUFFIX}"
      StrCpy $R7 ""
      ${If} ${FileExists} "$R8\*.*"
        !insertmacro baMoveBack "data"
        !insertmacro baMoveBack "electron"
        !insertmacro baMoveBack "ao-home.json"
        ${If} $R7 == ""
          Delete "$R8\README.txt"
          RMDir "$R8"
        ${EndIf}
      ${EndIf}
      StrCpy $R9 $R7
      Pop $R7
      Pop $R8
      Exch $R9
    FunctionEnd

    ; Stops setup with $baMessage after putting any stashed state back.
    Function baAbortSetup
      ${If} $baOldDir1 != ""
        Push $baOldDir1
        Call baRestoreState
        Pop $R7
      ${EndIf}
      ${If} $baOldDir2 != ""
        Push $baOldDir2
        Call baRestoreState
        Pop $R7
      ${EndIf}
      DetailPrint "$baMessage"
      MessageBox MB_OK|MB_ICONSTOP "$baMessage$\r$\n$\r$\nSetup stopped to keep your data safe. Close ${PRODUCT_NAME} and any terminal or program using its folders, then run setup again." /SD IDOK
      SetErrorLevel 3
      Quit
    FunctionEnd

    ; Runs once, after the app is closed and before the previous version's uninstaller.
    Function baGuardLegacyState
      ${If} $baGuardDone != "1"
        StrCpy $baGuardDone "1"
        Push $R1
        Push $R2
        Push $R3
        !insertmacro baGuardRoot SHELL_CONTEXT $baOldDir1
        ${If} $installMode == "all"
          !insertmacro baGuardRoot HKCU $baOldDir2
        ${EndIf}
        Pop $R3
        Pop $R2
        Pop $R1
      ${EndIf}
    FunctionEnd

    ; The elevated inner instance skips the app-running check, so it never reaches
    ; customCheckAppRunning. Sections run in order, so this one runs first.
    Section "-preserve state of a previous version"
      ${If} ${UAC_IsInnerInstance}
        Call baGuardLegacyState
      ${EndIf}
    SectionEnd
  !else
    ; Removes every entry of $INSTDIR except user state.
    Function un.baRemoveProgramFiles
      Push $R0
      Push $R1
      FindFirst $R0 $R1 "$INSTDIR\*.*"
      loop:
        StrCmp $R1 "" done
        StrCmp $R1 "." next
        StrCmp $R1 ".." next
        StrCmp $R1 "data" next
        StrCmp $R1 "electron" next
        StrCmp $R1 "ao-home.json" next
        ${If} ${FileExists} "$INSTDIR\$R1\*.*"
          RMDir /r "$INSTDIR\$R1"
        ${Else}
          Delete "$INSTDIR\$R1"
        ${EndIf}
      next:
        FindNext $R0 $R1
        Goto loop
      done:
        FindClose $R0
      Pop $R1
      Pop $R0
    FunctionEnd
  !endif
!macroend

; ---- template hooks

!macro customCheckAppRunning
  !insertmacro IS_POWERSHELL_AVAILABLE
  !insertmacro _CHECK_APP_RUNNING
  !ifndef BUILD_UNINSTALLER
    Call baGuardLegacyState
  !endif
!macroend

!macro customUnInstallCheck
  !insertmacro baAfterOldUninstall $baOldDir1
!macroend

!macro customUnInstallCheckCurrentUser
  !insertmacro baAfterOldUninstall $baOldDir2
!macroend

!macro customInstall
  ; State an interrupted earlier run left in the stash goes back before anything is created.
  Push "$INSTDIR"
  Call baRestoreState
  Pop $baMessage
  ${If} $baMessage != ""
    Call baAbortSetup
  ${EndIf}

  ; A marker that is missing or empty gets the default layout. Any other marker is the user's.
  StrCpy $0 ""
  ${If} ${FileExists} "$INSTDIR\ao-home.json"
    ClearErrors
    FileOpen $2 "$INSTDIR\ao-home.json" r
    ${IfNot} ${Errors}
      FileRead $2 $0
      FileClose $2
    ${EndIf}
  ${EndIf}
  ${If} $0 == ""
    CreateDirectory "$INSTDIR\data"
    CreateDirectory "$INSTDIR\data\worktrees"
    CreateDirectory "$INSTDIR\electron"
    FileOpen $0 "$INSTDIR\ao-home.json.new" w
    FileWrite $0 '{$\r$\n'
    FileWrite $0 '  "version": 1,$\r$\n'
    FileWrite $0 '  "dataDir": "data",$\r$\n'
    FileWrite $0 '  "electronDir": "electron",$\r$\n'
    FileWrite $0 '  "workspaceDir": "data/worktrees"$\r$\n'
    FileWrite $0 '}$\r$\n'
    FileClose $0
    Delete "$INSTDIR\ao-home.json"
    Rename "$INSTDIR\ao-home.json.new" "$INSTDIR\ao-home.json"
    SetFileAttributes "$INSTDIR\data" HIDDEN
    SetFileAttributes "$INSTDIR\electron" HIDDEN
    SetFileAttributes "$INSTDIR\ao-home.json" HIDDEN
  ${EndIf}

  ; Tells the next installer that this version's uninstaller leaves state alone.
  WriteRegStr SHELL_CONTEXT "${INSTALL_REGISTRY_KEY}" "PreservesState" "1"
!macroend

!macro customRemoveFiles
  ; User state stays exactly where it is: nothing here moves, renames or deletes it.
  SetOutPath $TEMP
  StrLen $R0 "$INSTDIR"
  ${If} $R0 > 3
    ; Twice, in case removing entries made the first listing skip one.
    Call un.baRemoveProgramFiles
    Call un.baRemoveProgramFiles
    ; Leave $INSTDIR in place when state remains so a later install can reuse it.
    RMDir "$INSTDIR"
  ${EndIf}
!macroend
