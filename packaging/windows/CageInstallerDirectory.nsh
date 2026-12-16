Var CageStageError

; PARENT is an absolute directory with a trailing backslash (including at
; drive roots). Return only a directory created by this invocation, or "".
; ?e captures GetLastError inside each call, before the plugin can change it.
!macro CreateCageStage PARENT OUT
  Push $7
  Push $8
  Push $9
  ClearErrors
  StrCpy ${OUT} ""
  StrCpy $CageStageError ""
  System::Call 'kernel32::GetTempFileNameW(w "${PARENT}", w "cag", i 0, w .r8) i .r9 ?e'
  Pop $7
  ${If} $9 == 0
    StrCpy $CageStageError "gettempfilename:$7"
  ${Else}
    System::Call 'kernel32::DeleteFileW(w r8) i .r9 ?e'
    Pop $7
    ${If} $9 == 0
      StrCpy $CageStageError "deletefile:$7"
    ${Else}
      System::Call 'kernel32::CreateDirectoryW(w r8, p 0) i .r9 ?e'
      Pop $7
      ${If} $9 == 0
        StrCpy $CageStageError "createdirectory:$7"
      ${Else}
        StrCpy ${OUT} $8
      ${EndIf}
    ${EndIf}
  ${EndIf}
  Pop $9
  Pop $8
  Pop $7
!macroend

; The fresh-install drive preference requires the same permissions as staging.
!macro PreferWritableInstallParent PARENT DEST
  !insertmacro CreateCageStage "${PARENT}" $1
  ${If} $1 != ""
    ClearErrors
    RMDir "$1"
    ${IfNot} ${Errors}
      StrCpy $INSTDIR "${DEST}"
    ${EndIf}
  ${EndIf}
  ClearErrors
!macroend
