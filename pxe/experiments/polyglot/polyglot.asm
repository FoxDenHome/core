; polyglot.efi: one UEFI binary for x64 and aarch64, in EFI Byte Code.
; It holds a native image for each and starts the one the firmware can load.
;
; aarch64 goes first: ARM firmware with an x64 emulator would accept the x64
; image too, whereas no x64 firmware takes an aarch64 one.

include 'ebc.inc'
include 'efi.inc'
include 'format.inc'
include 'utf8.inc'

format peebc efi
entry EfiMain

section '.text' code executable readable

; Print(string at @R0(0,+16))
Print:
  MOVREL    R1, gST
  MOV       R1, @R1
  MOVn      R1, @R1(EFI_SYSTEM_TABLE.ConOut)
  PUSHn     @R0(0,+16)
  PUSHn     R1
  CALLEX    @R1(SIMPLE_TEXT_OUTPUT_INTERFACE.OutputString)
  MOV       R0, R0(+2,0)
  RET

macro say text
  MOVREL    R1, text
  PUSH      R1
  CALL      Print
  POP       R1
end macro

; TryImage: R4 = image, R5 = its size. Only returns if it didn't load, or exited
TryImage:
  MOVREL    R1, hImage
  PUSHn     R1                                    ; ImageHandle (out)
  PUSHn     R5                                    ; SourceSize
  PUSHn     R4                                    ; SourceBuffer
  MOVREL    R1, DevicePath
  PUSHn     @R1                                   ; DevicePath
  MOVREL    R1, hSelf
  PUSHn     @R1                                   ; ParentImageHandle
  XOR       R1, R1
  PUSHn     R1                                    ; BootPolicy = FALSE
  MOVREL    R1, gBS
  MOV       R1, @R1
  CALLEX    @R1(EFI_BOOT_SERVICES.LoadImage)
  MOV       R0, R0(+6,0)
  CMPI64eq  R7, 0
  JMPcs     Loaded
  say       msgRefused
  RET
Loaded:
  say       msgLoaded
  XOR       R1, R1
  PUSHn     R1                                    ; ExitData
  PUSHn     R1                                    ; ExitDataSize
  MOVREL    R1, hImage
  PUSHn     @R1                                   ; ImageHandle
  MOVREL    R1, gBS
  MOV       R1, @R1
  CALLEX    @R1(EFI_BOOT_SERVICES.StartImage)
  MOV       R0, R0(+3,0)
  MOVREL    R1, started
  MOVIq     @R1, 1
  RET

; HandleProtocol(R4 = handle, R5 = &guid, R6 = &interface)
GetProtocol:
  PUSHn     R6
  PUSHn     R5
  PUSHn     R4
  MOVREL    R1, gBS
  MOV       R1, @R1
  CALLEX    @R1(EFI_BOOT_SERVICES.HandleProtocol)
  MOV       R0, R0(+3,0)
  RET

EfiMain:
  MOVn      R4, @R0(EFI_MAIN_PARAMETERS.ImageHandle)
  MOVREL    R1, hSelf
  MOV       @R1, R4
  MOVn      R2, @R0(EFI_MAIN_PARAMETERS.SystemTable)
  MOVREL    R1, gST
  MOV       @R1, R2
  MOVn      R2, @R2(EFI_SYSTEM_TABLE.BootServices)
  MOVREL    R1, gBS
  MOV       @R1, R2
  say       msgHello

  ; The payload has to be given the device we came from: iPXE uses its NIC
  MOVREL    R5, LoadedImageGuid
  MOVREL    R6, LoadedImage
  CALL      GetProtocol
  CMPI64eq  R7, 0
  JMPcc     Failed
  MOVREL    R1, LoadedImage
  MOV       R1, @R1
  MOVn      R4, @R1(EFI_OPEN_PROTOCOL.DeviceHandle)
  MOVREL    R5, DevicePathGuid
  MOVREL    R6, DevicePath
  CALL      GetProtocol
  CMPI64eq  R7, 0
  JMPcc     Failed

  say       msgAA64
  MOVREL    R4, imgAA64
  MOVI      R5, imgAA64_size
  CALL      TryImage
  MOVREL    R1, started
  MOV       R1, @R1
  CMPI64eq  R1, 1
  JMPcs     Done

  say       msgX64
  MOVREL    R4, imgX64
  MOVI      R5, imgX64_size
  CALL      TryImage
  MOVREL    R1, started
  MOV       R1, @R1
  CMPI64eq  R1, 1
  JMPcs     Done
Failed:
  say       msgFailed
  MOVIq     R7, EFI_UNSUPPORTED
Done:
  RET

section '.data' data readable writeable
  align 8
  gST:         dq 0
  gBS:         dq 0
  hSelf:       dq 0
  hImage:      dq 0
  LoadedImage: dq 0
  DevicePath:  dq 0
  started:     dq 0
  LoadedImageGuid: EFI_GUID { 0x5B1B31A1, 0x9562, 0x11d2, {0x8E, 0x3F, 0x00, 0xA0, 0xC9, 0x69, 0x72, 0x3B} }
  DevicePathGuid:  EFI_GUID { 0x09576e91, 0x6d3f, 0x11d2, {0x8e, 0x39, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b} }
  msgHello:    du "POLYGLOT: EFI Byte Code stub running", 13, 10, 0
  msgAA64:     du "POLYGLOT: offering the aarch64 image: ", 0
  msgX64:      du "POLYGLOT: offering the x64 image: ", 0
  msgRefused:  du "refused by the firmware", 13, 10, 0
  msgLoaded:   du "loaded, starting it", 13, 10, 0
  msgFailed:   du "POLYGLOT: nothing here runs on this machine", 13, 10, 0

  align 4096
  imgAA64:     file 'aa64.efi'
  imgAA64_size = $ - imgAA64
  align 4096
  imgX64:      file 'x64.efi'
  imgX64_size = $ - imgX64
