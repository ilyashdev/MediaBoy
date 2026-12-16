; Native CGB. ROM0 $2000-$3fff contains 512 2bpp tiles.
; MBC5 banks 1..511 contain whole frames, $ff changes bank, $00 loops.
; $1ff0: audio enabled, bank low/high, address low/high, mode flag.
IF DEF(V3)
IF DEF(CH3)
DEF V3_VBLANK_TILES EQU 72
ELSE
DEF V3_VBLANK_TILES EQU 35
ENDC
ENDC
IF DEF(V3) && !DEF(CH3)
SECTION "Raster interrupt", ROM0[$48]
    jp Raster
SECTION "Timer interrupt", ROM0[$50]
    jp AudioTick
ELSE
SECTION "Wave interrupt", ROM0[$48]
    jp Wave
ENDC
; Shadow map $c000 and attributes $c400 have the hardware stride of 32.
SECTION "Entry", ROM0[$100]
    di
    jp Init
SECTION "Native", ROM0[$150]
Init:
    ld sp, $fffe
    xor a
    ld [$ffff], a
    ldh [$ff26], a
    ldh [$ff41], a
    ld [$3000], a
    ldh a, [$ff40]
    bit 7, a
    jr z, .off
    call Sync
.off
    xor a
    ldh [$ff40], a
    ld a, 1
    ldh [$ff4d], a
    stop
    xor a
    ldh [$ff42], a
    ldh [$ff43], a
    ldh [$ff4f], a
    ld hl, $2000
    call LoadTiles
    ld a, 1
    ldh [$ff4f], a
    call LoadTiles
    xor a
    ldh [$ff4f], a
IF DEF(V3)
    ld a, $d8
    ldh [$ffa2], a ; active raster page
    xor a
    ld hl, $fe00
    ld b, 160
.clear
    ld [hli], a
    dec b
    jr nz, .clear
    ld hl, $ce70
    ld b, 64
.clearPal
    ld [hli], a
    dec b
    jr nz, .clearPal
ENDC
    ld a, $1c
    ldh [$ff8b], a
Restart:
    ld a, 1
    ldh [$ff83], a ; rewind audio only when first frame is presented
IF DEF(V3)
    xor a
    ld hl, $ce70
    ld b, 64
.restartClear
    ld [hli], a
    dec b
    jr nz, .restartClear
ENDC
    xor a
    ldh [$ff80], a
    ldh [$ff82], a
NextBank:
    ldh a, [$ff80]
    inc a
    ldh [$ff80], a
    jr nz, .map
    ld a, 1
    ldh [$ff82], a
.map
    ldh a, [$ff82]
    ld [$3000], a
    ldh a, [$ff80]
    ld [$2000], a
    ld de, $4000
Frame:
    ld a, [de]
    and a
    jr z, Restart
    cp $ff
    jr z, NextBank
    ld b, a
    and $fe
    ldh [$ff81], a
    xor a
    ldh [$ff88], a
    inc de
IF DEF(V3)
    call ReadFX
ENDC
    ld hl, $ce00
    bit 0, b
    jr nz, .delta
    ld b, 64
.full
    ld a, [de]
    inc de
    ld [hli], a
    dec b
    jr nz, .full
    jp .mapStart
.delta
    ld c, 4
.group
    ld a, [de]
    inc de
    ld b, a
    FOR i, 8
        bit i, b
        jr z, .keep{d:i}
        REPT 2
            ld a, [de]
            inc de
            ld [hli], a
        ENDR
        jr .next{d:i}
.keep{d:i}
        inc l
        inc l
.next{d:i}
    ENDR
    dec c
    jp nz, .group
.mapStart
    ld hl, $c000
.command
    ld a, [de]
    inc de
    and a
    jr z, .ready
    cp $80
    jp z, Bitmap
    bit 7, a
    jr nz, .skip
    bit 6, a
    jr nz, .fill
    ld b, a
.literal
    ld a, [de]
    inc de
    ld [hl], a
    set 2, h
    ld a, [de]
    inc de
    ld [hli], a
    res 2, h
    dec b
    jr nz, .literal
    jr .command
.fill
    and 63
    jr z, .tiles
    ld b, a
    ld a, [de]
    inc de
    ld c, a
.repeat
    ld [hl], c
    set 2, h
    ld a, [de]
    ld [hli], a
    res 2, h
    dec b
    jr nz, .repeat
    inc de
    jr .command
.skip
    and 127
    ld c, a
    ld b, 0
    add hl, bc
    jr .command
.tiles
    ; $40 ends the map with a variable-length bank-1 tile update.
    ; Stage in WRAM while the current frame is still being displayed.
    ld a, [de]
    inc de
    ldh [$ff88], a
    ld a, [de]
    inc de
    ldh [$ff89], a
    ld a, [de]
    inc de
    ldh [$ff8a], a
.ready
IF DEF(V3)
    call SaveTop
ENDC
    ldh a, [$ff40]
    bit 7, a
    jr z, .offUpload
IF DEF(V3) && !DEF(CH3)
    call Sync
    call Upload
    call RepeatTop
    call RefillAudio
ELSE
    call Sync
IF DEF(V3)
    call RepeatTop
ENDC
.upload
    ; Build the inactive map one refresh before the palette/tile switch.
    ; $18 and $1c are the GDMA destination high bytes for $9800/$9c00.
    ldh a, [$ff8b]
    xor 4
    ldh [$ff8b], a
    xor a
    ldh [$ff4f], a
    ld a, $c0
    call Upload
    ld a, 1
    ldh [$ff4f], a
    ld a, $c4
    call Upload
ENDC
    jr .afterUpload
.offUpload
    ldh a, [$ff8b]
    xor 4
    ldh [$ff8b], a
    xor a
    ldh [$ff4f], a
    ld a, $c0
    call UploadRaw
    ld a, 1
    ldh [$ff4f], a
    ld a, $c4
    call UploadRaw
.afterUpload
    call Stage
    ld hl, $ce00
    ldh a, [$ff40]
    bit 7, a
    jr z, .present
    call Sync
.present
    ldh a, [$ff83]
    and a
    jr z, .maps
    xor a
    ldh [$ff83], a
    ld a, [$1ff0]
    and a
IF !DEF(V3)
    jr z, .maps
    call StartWave
ELIF DEF(CH3)
    call StartWave
ELSE
    call StartAudio
ENDC
.maps
    ldh a, [$ff88]
    and a
    jr z, .palette
IF DEF(V3) && !DEF(CH3)
    call TransferTiles
ELIF DEF(V3)
    ldh a, [$ffa0]
    ldh [$ff51], a
    ldh a, [$ffa1]
    ldh [$ff52], a
    ldh a, [$ff89]
    ldh [$ff53], a
    ldh a, [$ff8a]
    ldh [$ff54], a
    ldh a, [$ff88]
    dec a
    ldh [$ff55], a
ELSE
    ld a, $c8
    ldh [$ff51], a
    xor a
    ldh [$ff52], a
    ldh a, [$ff89]
    ldh [$ff53], a
    ldh a, [$ff8a]
    ldh [$ff54], a
    ldh a, [$ff88]
    dec a
    ldh [$ff55], a
ENDC
.palette
    ld a, $80
    ldh [$ff68], a
IF DEF(V3)
    ld c, $69
    REPT 64
        ld a, [hli]
        ldh [c], a
    ENDR
    call ShowFX
ELSE
    REPT 64
        ld a, [hli]
        ldh [$ff69], a
    ENDR
ENDC
    ldh a, [$ff8b]
    and 4
    add a
IF DEF(V3) && !DEF(CH3)
    or $93
    ldh [$ff40], a
    ld a, [$ffff]
    and a
    jr nz, .refillPresent
    call EnableIRQs
    jr .afterPresent
.refillPresent
    call RefillAudio
.afterPresent
ELIF DEF(V3)
    or $93
    ldh [$ff40], a
ELSE
    or $91
    ldh [$ff40], a
ENDC
    ldh a, [$ff81]
    dec a ; one Sync already required between map and tile uploads
    ld b, a
.hold
    dec b
    jp z, Frame
    call Sync
IF DEF(V3)
    call RepeatTop
IF !DEF(CH3)
    call RefillAudio
ENDC
ENDC
    jr .hold

Sync:
    ldh a, [$ff44]
    cp 144
    jr nc, Sync
.wait
    ldh a, [$ff44]
    cp 144
    jr nz, .wait
    ret

IF DEF(V3) && !DEF(CH3)
Upload:
    ld a, [$1ff0]
    and a
    jp z, .fast
    ; Chunked VBlank A GDMA: 2 blocks immediately, then 8 halt-synced chunks.
    ldh a, [$ff8b]
    xor 4
    ldh [$ff8b], a
    ld c, a
    xor a
    ldh [$ff4f], a
    ld a, $c0
    ldh [$ff51], a
    xor a
    ldh [$ff52], a
    ld a, c
    ldh [$ff53], a
    xor a
    ldh [$ff54], a
    ld a, 1
    ldh [$ff55], a ; 2 blocks of Plane 0
    halt
    ld a, 9
    ldh [$ff55], a ; +10 = 12
    halt
    ld a, 9
    ldh [$ff55], a ; +10 = 22
    halt
    ld a, 9
    ldh [$ff55], a ; +10 = 32
    halt
    ld a, 5
    ldh [$ff55], a ; +6 = 38 (Plane 0 complete)
    ld a, 1
    ldh [$ff4f], a
    ld a, $c4
    ldh [$ff51], a
    xor a
    ldh [$ff52], a
    ldh a, [$ff8b]
    ldh [$ff53], a
    xor a
    ldh [$ff54], a
    ld a, 1
    ldh [$ff55], a ; 2 blocks of Plane 1
    halt
    ld a, 9
    ldh [$ff55], a ; +10 = 12
    halt
    ld a, 9
    ldh [$ff55], a ; +10 = 22
    halt
    ld a, 9
    ldh [$ff55], a ; +10 = 32
    halt
    ld a, 5
    ldh [$ff55], a ; +6 = 38 (Plane 1 complete)
    ret
.fast
    ldh a, [$ff8b]
    xor 4
    ldh [$ff8b], a
    xor a
    ldh [$ff4f], a
    ld a, $c0
    call UploadRaw
    ld a, 1
    ldh [$ff4f], a
    ld a, $c4
.fallthrough
ENDC
IF !DEF(V3) || DEF(CH3)
Upload:
ENDC
UploadRaw:
    ldh [$ff51], a
    xor a
    ldh [$ff52], a
    ldh [$ff54], a
    ldh a, [$ff8b]
    ldh [$ff53], a
IF DEF(V3)
    ld a, 37
ELSE
    ld a, 35 ; 36 blocks of 16 bytes, GDMA
ENDC
    ldh [$ff55], a
    ret

LoadTiles:
    ld de, $8000
.copy
    ld a, [hli]
    ld [de], a
    inc de
    bit 4, d
    jr z, .copy
    ret
IF DEF(V3) && !DEF(CH3)
StartAudio:
    ld a, [$1ff0]
    and a
    ret z
    push hl
    ldh a, [$ff40]
    bit 7, a
    jr nz, .rewind
    ; Boot: initialize 4 idle DACs, 20-sample ramp, and prefill Refresh 0.
    ld a, $80
    ldh [$ff26], a
    xor a
    ldh [$ff24], a
    ldh [$ff25], a
    ldh [$ff12], a
    ldh [$ff17], a
    ldh [$ff1a], a
    ldh [$ff21], a
    ld a, $08
    ldh [$ff12], a
    ldh [$ff17], a
    ldh [$ff21], a
    ld a, $80
    ldh [$ff1a], a
    xor a
    ldh [$ffa5], a
    ld hl, $c800
    ld b, 20
    ld a, 1
.ramp
    ld [hli], a
    inc a
    dec b
    jr nz, .ramp
    ld a, 20
    ldh [$ffa4], a
.rewind
    ld hl, $1ff1
    FOR i, 4
        ld a, [hli]
        ldh [$ff84+i], a
    ENDR
    pop hl
    ld a, 21
    ldh [$ffa6], a
    ldh a, [$ff40]
    bit 7, a
    ret nz
    jp RefillAudio

EnableIRQs:
    ld a, $40
    ldh [$ff41], a
    ld a, [$1ff0]
    and a
    jr z, .silent
    xor a
    ldh [$ff04], a
    ld a, $c7
    ldh [$ff06], a
    ld a, $f0
    ldh [$ff05], a
    ld a, 5
    ldh [$ff07], a
    xor a
    ldh [$ff0f], a
    ld a, 6
    ld [$ffff], a
    ei
    ret
.silent
    xor a
    ldh [$ff0f], a
    ld a, 2
    ld [$ffff], a
    ei
    ret

TransferTiles:
    ldh a, [$ffa0]
    ldh [$ff51], a
    ldh a, [$ffa1]
    ldh [$ff52], a
    ldh a, [$ff89]
    ldh [$ff53], a
    ldh a, [$ff8a]
    ldh [$ff54], a
    ldh a, [$ff88]
    ld b, a
    ld a, [$1ff0]
    and a
    jr z, .single
    ldh a, [$ff40]
    bit 7, a
    jr z, .single
    ld a, b
    cp 4
    jr c, .single
    ; First chunk: 3 tiles immediately, then up to 8 per AudioTick.
    ; CGB GDMA auto-increments FF51-FF54 across chunks.
    ld a, 2
    ldh [$ff55], a
    ld a, b
    sub 3
    ld b, a
.chunkLoop
    halt
    ld a, b
    cp 9
    jr c, .single
    ld a, 7
    ldh [$ff55], a
    ld a, b
    sub 8
    ld b, a
    jr .chunkLoop
.single
    ld a, b
    dec a
    ldh [$ff55], a
    ret

AudioTick:
    push af
    push hl
    ld h, $c8
    ldh a, [$ffa5]
    ld l, a
    inc a
    ldh [$ffa5], a
    ld l, [hl]
    ld h, $10
    ld a, [hl]
    ldh [$ff24], a
    inc h
    ld a, [hl]
    ldh [$ff25], a
    pop hl
    pop af
    reti

RefillAudio:
    ld a, [$1ff0]
    and a
    ret z
    push bc
    push de
    push hl
    ldh a, [$ff84]
    ld [$2000], a
    ldh a, [$ff85]
    ld [$3000], a
    ldh a, [$ff86]
    ld e, a
    ldh a, [$ff87]
    ld d, a
    ld b, $c8
    ldh a, [$ffa4]
    ld c, a
    ; Seven 22-sample groups. Bits 7..1 select absolute mu-law
    ; (1) or DPCM (0). Bit 0 is a sentinel, shifted out last.
    ld h, HIGH(DpcmStep)
    ld a, [de]
    ldh [$ffa9], a
    inc de
    bit 7, d
    jr z, .group
    call .advance
.group
    ld a, 11
    ldh [$ffa8], a
    ldh a, [$ffa9]
    add a
    ldh [$ffa9], a
    jp z, .done
    jr c, .decode1
    FOR mode, 2
.decode{d:mode}
        FOR half, 2
            ld a, [de]
            IF half == 0
                swap a
            ENDC
            and $0f
            IF mode == 0
                or LOW(DpcmStep)
                ld l, a
                ldh a, [$ffa6]
                add a, [hl]
            ELSE
                or LOW(MuLawLevel)
                ld l, a
                ld a, [hl]
            ENDC
            ; DPCM following mu-law predicts from the last absolute sample.
            IF mode == 0 || half == 1
                ldh [$ffa6], a
            ENDC
            ld [bc], a
            inc c
        ENDR
        inc de
        bit 7, d
        jr z, .nowrap{d:mode}
        call .advance
.nowrap{d:mode}
        ldh a, [$ffa8]
        dec a
        ldh [$ffa8], a
        jr nz, .decode{d:mode}
        jp .group
    ENDR
.done
    ld a, c
    ldh [$ffa4], a
    ld a, e
    ldh [$ff86], a
    ld a, d
    ldh [$ff87], a
    ldh a, [$ff80]
    ld [$2000], a
    ldh a, [$ff82]
    ld [$3000], a
    pop hl
    pop de
    pop bc
    ret
.advance
    ld de, $4000
    ldh a, [$ff84]
    inc a
    ldh [$ff84], a
    jr nz, .map
    ld a, 1
    ldh [$ff85], a
.map
    ldh a, [$ff85]
    ld [$3000], a
    ldh a, [$ff84]
    ld [$2000], a
    ret
ELSE
StartWave:
IF DEF(V3)
    and a
    jr z, .silent
ENDC
    push hl
    ld hl, $1ff1
    FOR i, 4
        ld a, [hli]
        ldh [$ff84+i], a
    ENDR
    pop hl
    ld a, $80
    ldh [$ff26], a
    ld a, $77
    ldh [$ff24], a
    ld a, $44
    ldh [$ff25], a
    ld a, $20
    ldh [$ff1c], a
IF DEF(V3)
.silent
ENDC
    ld a, 3
    ldh [$ff45], a
    ld a, $40
    ldh [$ff41], a
    xor a
    ldh [$ff0f], a
    ld a, 2
    ld [$ffff], a
    ei
    ret

; Four 32-sample wave blocks per display refresh. No LYC match during GDMA.
Wave:
    push af
    push hl
IF DEF(V3)
    ldh a, [$ffa4]
    ld h, a
    ldh a, [$ff45]
    cp h
    jp nz, Raster
    ld a, [$1ff0]
    and a
    jp z, Wave.schedule
ENDC
    ldh a, [$ff84]
    ld [$2000], a
    ldh a, [$ff85]
    ld [$3000], a
    ldh a, [$ff86]
    ld l, a
    ldh a, [$ff87]
    ld h, a
    ld a, [$1ff5]
    and a
    jp z, .raw
    ; Expand while the preceding CH3 block still plays. Both paths
    ; take the same time so the waveform does not depend on hit rate.
    push bc
    push de
    ld a, [hli]
    ld b, a
    FOR i, 8
        bit i, b
        jr z, .literal{d:i}
        ld a, [hli]
        ld e, a
        ld d, $10
        ld a, [de]
        ldh [$ff90+2*i], a
        inc d
        ld a, [de]
        jr .pair{d:i}
.literal{d:i}
        ld a, [hli]
        ldh [$ff90+2*i], a
        ld a, [hli]
        REPT 8
            nop
        ENDR
.pair{d:i}
        ldh [$ff91+2*i], a
    ENDR
    pop de
    pop bc
    xor a
    ldh [$ff1a], a
    FOR i, 16
        ldh a, [$ff90+i]
        ldh [$ff30+i], a
    ENDR
    jr .trigger
.raw
    xor a
    ldh [$ff1a], a
    FOR i, 16
        ld a, [hli]
        ldh [$ff30+i], a
    ENDR
.trigger
    ld a, $80
    ldh [$ff1a], a
IF DEF(V3)
    ldh a, [$ff45]
    cp 42
    jr z, .p38
    cp 119
    jr z, .p38
    ld a, $ed ; period 275 for 39-line slot
    jr .setPeriod
.p38
    ld a, $f4 ; period 268 for 38-line slot
.setPeriod
ELSE
    ld a, $f6 ; period 266, allow for wave RAM reload during 38-line slot
ENDC
    ldh [$ff1d], a
    ld a, $86
    ldh [$ff1e], a
    bit 7, h
    jr nz, .advance
    ld a, [$1ff5]
    and a
    jr z, .save
    ld a, h
    cp $7f
    jr nz, .save
    ld a, l
    cp $f0
    jr c, .save
.advance
    ld l, 0
    ld h, $40
    ldh a, [$ff84]
    inc a
    ldh [$ff84], a
    jr nz, .save
    ld a, 1
    ldh [$ff85], a
.save
    ld a, l
    ldh [$ff86], a
    ld a, h
    ldh [$ff87], a
    ldh a, [$ff80]
    ld [$2000], a
    ldh a, [$ff82]
    ld [$3000], a
.schedule
    ldh a, [$ff45]
    cp 119
    jr z, .wrap
    cp 42
    jr z, .short
    add 39
    jr .next
.short
    add 38
    jr .next
.wrap
IF DEF(V3)
    ld a, 144 ; all audio blocks sent
.next
    ldh [$ffa4], a
    jp NextEvent
ELSE
    ld a, 3
.next
    ldh [$ff45], a
    pop hl
    pop af
    reti
ENDC
ENDC
Bitmap:
    ld c, 9
.pair
    FOR i, 40
        IF i % 8 == 0
            ld a, [de]
            inc de
            ld b, a
        ENDC
        bit i % 8, b
        jr z, .keep{d:i}
        ld a, [de]
        inc de
        ld [hl], a
        set 2, h
        ld a, [de]
        inc de
        ld [hli], a
        res 2, h
        jr .next{d:i}
.keep{d:i}
        inc hl
.next{d:i}
        IF i == 19 || i == 39
            ld a, l
            add 12
            ld l, a
            jr nc, .nowrap{d:i}
            inc h
.nowrap{d:i}
        ENDC
    ENDR
    dec c
    jp nz, .pair
    jp Frame.command

; Stage into WRAM during the refresh after the hidden map upload.
Stage:
    ldh a, [$ff88]
    and a
    jr nz, .start
    ret
.start
IF DEF(V3)
    ; Keep the default WRAM bank selected. 127 tiles occupy $d000-$d7ef.
    ld hl, $d000
    push af
    ld a, h
    ldh [$ffa0], a
    ld a, l
    ldh [$ffa1], a
    pop af
ELSE
    ld hl, $c800
ENDC
    bit 7, a
    jr nz, .packed
    ld b, a
.raw
    REPT 16
        ld a, [de]
        inc de
        ld [hli], a
    ENDR
    dec b
IF DEF(V3)
    ld a, b
    cp V3_VBLANK_TILES
    jr nz, .rawNext
    call StreamTiles
.rawNext
    ld a, b
    and a
ENDC
    jr nz, .raw
    ret
.packed
    and 127
    ldh [$ff88], a
    ldh [$ff8c], a
.flags
    ld a, [de]
    inc de
    ldh [$ff8d], a
    ld a, 4
    ldh [$ff8e], a
.dispatch
    ldh a, [$ff8d]
    and 3
    jp z, .literal
    cp 1
    jp z, .rows
    ; low plane, then high plane or XOR residual
    ld a, [de]
    inc de
    ld b, a
    ld c, 0
    FOR i, 8
        bit i, b
        jr z, .lo{d:i}
        ld a, [de]
        inc de
        ld c, a
.lo{d:i}
        ld [hl], c
        IF i < 7
            inc l
            inc l
        ENDC
    ENDR
    ld a, l
    sub 14
    ld l, a
    ld a, [de]
    inc de
    ld b, a
    ld c, 0
    ldh a, [$ff8d]
    bit 0, a
    jp nz, .xor
    FOR i, 8
        bit i, b
        jr z, .hi{d:i}
        ld a, [de]
        inc de
        ld c, a
.hi{d:i}
        ld a, c
        inc l
        ld [hli], a
    ENDR
    jp .done
.xor
    FOR i, 8
        bit i, b
        jr z, .x{d:i}
        ld a, [de]
        inc de
        ld c, a
.x{d:i}
        ld a, c
        xor [hl]
        inc l
        ld [hli], a
    ENDR
    jp .done
.literal
    REPT 16
        ld a, [de]
        inc de
        ld [hli], a
    ENDR
    jp .done
.rows
    ld a, [de]
    inc de
    ld b, a
    FOR i, 8
        bit i, b
        jr z, .rawrow{d:i}
        ld a, [de]
        inc de
        push bc
        ld c, a
        ld b, $12
        ld a, [bc]
        ld [hli], a
        inc b
        ld a, [bc]
        pop bc
        jr .row{d:i}
.rawrow{d:i}
        ld a, [de]
        inc de
        ld [hli], a
        ld a, [de]
        inc de
.row{d:i}
        ld [hli], a
    ENDR
.done
    ldh a, [$ff8c]
    dec a
    ldh [$ff8c], a
    jr z, .end
IF DEF(V3)
    cp V3_VBLANK_TILES
    jr nz, .nextTile
    call StreamTiles
.nextTile
ENDC
    ldh a, [$ff8d]
    rlca
    rlca
    rlca
    rlca
    rlca
    rlca
    ldh [$ff8d], a
    ldh a, [$ff8e]
    dec a
    ldh [$ff8e], a
    jp nz, .dispatch
    jp .flags
.end
    ret
ASSERT @ <= $1000
IF DEF(V3) && !DEF(CH3)
SECTION "PCM NR50 table", ROM0[$1000]
LvlNR50:
    db $00, $00, $00, $01, $11, $12, $22, $23, $33, $34, $44, $45, $55, $56, $66, $67
    db $77, $72, $22, $24, $44, $25, $45, $26, $55, $44, $56, $54, $66, $64, $44, $47
    db $77, $45, $75, $44, $55, $76, $54, $56, $44, $46, $66
SECTION "DPCM step table", ROM0[$1080]
DpcmStep:
    db 0, 1, 255, 2, 254, 3, 253, 4, 0, 252, 6, 250, 9, 247, 14, 242
MuLawLevel:
    db 0, 5, 9, 12, 15, 17, 19, 20, 22, 23, 25, 27, 30, 33, 37, 42
SECTION "PCM NR51 table", ROM0[$1100]
LvlNR51:
    db $00, $01, $11, $11, $11, $11, $11, $11, $11, $11, $11, $11, $11, $11, $11, $11
    db $11, $17, $77, $73, $33, $73, $33, $73, $33, $37, $33, $37, $33, $37, $77, $73
    db $33, $77, $37, $7f, $77, $37, $7f, $77, $ff, $f7, $77
ELSE
SECTION "Wave dictionary", ROM0[$1000]
    ds 512, 0
ENDC
IF DEF(V3)
SECTION "Native effects", ROM0[$1400]
; HL points to the still undecoded GDMA tail. Only the completed
; prefix is read by HDMA. Bank 1 stays selected until presentation.
StreamTiles:
    push bc
    ld a, h
    ldh [$ffa0], a
    ld a, l
    ldh [$ffa1], a
    ld a, $d0
    ldh [$ff51], a
    xor a
    ldh [$ff52], a
    ldh a, [$ff89]
    ldh [$ff53], a
    ld b, a
    ldh a, [$ff8a]
    ldh [$ff54], a
    ld c, a
    ldh a, [$ff88]
    sub V3_VBLANK_TILES
    push af
    ; Advance the destination by 16 bytes per early tile.
    push hl
    ld h, 0
    ld l, a
    REPT 4
        add hl, hl
    ENDR
    add hl, bc
    ld a, h
    ldh [$ff89], a
    ld a, l
    ldh [$ff8a], a
    pop hl
    ld a, V3_VBLANK_TILES
    ldh [$ff88], a
    pop af
    dec a
    or $80
    ld b, a
    ; Recheck mode 2 after DI so an audio interrupt cannot move
    ; the start into mode 0. Keep interrupts enabled while waiting.
.wait
    ldh a, [$ff41]
    and 3
    cp 2
    jr nz, .wait
    di
    ldh a, [$ff41]
    and 3
    cp 2
    jr z, .start
    ei
    jr .wait
.start
    ld a, b
    ldh [$ff55], a
    ei
    pop bc
    ret
ReadFX:
    push bc
    ld a, [de]
    inc de
    ld c, a
    bit 7, c
    jr z, .even
    ldh a, [$ff81]
    inc a
    ldh [$ff81], a
.even
    ; Expand tagged writes into the inactive page, terminated by $ff.
    ldh a, [$ffa2]
    xor 1
    ld h, a
    ld l, 0
    bit 3, c
    jr z, .noRaster
.event
    ld a, [de]
    inc de
    ld b, a
    and $78
    add 15
    ld [hli], a
    ld a, b
    and 7
    REPT 3
        rlca
    ENDR
    or $80
    ld [hli], a
    REPT 8
        ld a, [de]
        inc de
        ld [hli], a
    ENDR
    bit 7, b
    jr nz, .event
.noRaster
    ld a, $ff
    ld [hl], a
    ; Up to 10 OBJ sprites ($ce42..$ce69) and 8 OBJ palettes ($ce70..$ceaf).
    bit 1, c
    jp z, .zeroObjs
    ld a, [de]
    inc de
    ld b, a ; objCount 1..10
    push bc
    ld a, [de]
    inc de
    ld c, a ; palMask
    FOR p, 8
        bit p, c
        jr z, .skipPal{d:p}
        FOR j, 6
            ld a, [de]
            inc de
            ld [$ce70+8*p+2+j], a
        ENDR
.skipPal{d:p}
    ENDR
    pop bc
    ld hl, $ce42
    ld a, 10
    sub b
    push af
.objCopy
    REPT 4
        ld a, [de]
        inc de
        ld [hli], a
    ENDR
    dec b
    jr nz, .objCopy
    pop af
    jr z, .checkScroll
    ld b, a
    xor a
.objZeroRem
    ld [hli], a
    inc l
    inc l
    inc l
    dec b
    jr nz, .objZeroRem
    jr .checkScroll
.zeroObjs
    xor a
    FOR i, 10
        ld [$ce42+4*i], a
    ENDR
.checkScroll
    bit 0, c
    jr nz, .hasScroll
    xor a
    ld [$ce40], a
    ld [$ce41], a
    jp .end
.hasScroll
    ld a, [de]
    inc de
    ld b, a
    and 7
    ld [$ce40], a
    ld c, a
    ld a, b
    REPT 4
        rlca
    ENDR
    and 7
    ld [$ce41], a
    ld b, a
    or c
    jp z, .end
    ld a, c
    and a
    jp z, .checkBot
    FOR i, 18
        ld hl, $c000+32*i+20
        ld a, [de]
        inc de
        ld [hl], a
        set 2, h
        ld a, [de]
        inc de
        ld [hl], a
    ENDR
.checkBot
    ld a, b
    and a
    jp z, .end
    FOR i, 20
        ld hl, $c000+32*18+i
        ld a, [de]
        inc de
        ld [hl], a
        set 2, h
        ld a, [de]
        inc de
        ld [hl], a
    ENDR
    ld a, c
    and a
    jp z, .end
    ld hl, $c000+32*18+20
    ld a, [de]
    inc de
    ld [hl], a
    set 2, h
    ld a, [de]
    inc de
    ld [hl], a
.end
    pop bc
    ret
ShowFX:
    push de
    ld hl, $ce40
    ld a, [hli]
    ldh [$ff43], a
    ld a, [hli]
    ldh [$ff42], a
    ld de, $fe00
    REPT 40
        ld a, [hli]
        ld [de], a
        inc e
    ENDR
    ld hl, $ce70
    ld a, $80
    ldh [$ff6a], a
    ld c, $6b
    REPT 64
        ld a, [hli]
        ldh [c], a
    ENDR
    pop de
    ldh a, [$ffa2]
    xor 1
    ldh [$ffa2], a
ResetEvents:
    xor a
    ldh [$ffa3], a
IF DEF(CH3)
    ld a, 3
    ldh [$ffa4], a
    ldh [$ff45], a
    ret
ELSE
    ldh a, [$ffa2]
    ld h, a
    ld l, 0
    ld a, [hl]
    ldh [$ff45], a
    ret
ENDC

; Preserve the full top palette while $ce00 becomes the next delta base.
SaveTop:
    ldh a, [$ffa2]
    xor 1
    ld h, a
    ld l, $80
    FOR i, 64
        ld a, [$ce00+i]
        ld [hli], a
    ENDR
    ret
RepeatTop:
    ldh a, [$ffa2]
    ld h, a
    ld l, 0
    ld a, [hl]
    cp $ff
    jp z, .skip
    ld l, $80
    ld a, $80
    ldh [$ff68], a
    ld c, $69
    REPT 64
        ld a, [hli]
        ldh [c], a
    ENDR
.skip
    jp ResetEvents

Raster:
IF DEF(CH3)
    ldh a, [$ffa2]
    ld h, a
    ldh a, [$ffa3]
    ld l, a
    add 10
    ldh [$ffa3], a
    inc l
    ld a, [hli]
    ldh [$ff68], a
.wait
    ldh a, [$ff41]
    and 3
    jr nz, .wait
    REPT 8
        ld a, [hli]
        ldh [$ff69], a
    ENDR
NextEvent:
    ldh a, [$ffa2]
    ld h, a
    ldh a, [$ffa3]
    ld l, a
    ldh a, [$ffa4]
    cp [hl]
    jr c, .set
    ld a, [hl]
.set
    cp 144
    jr nz, .next
    ld a, 3
.next
    ldh [$ff45], a
    pop hl
    pop af
    reti
ELSE
    push af
    push hl
    ldh a, [$ffa2]
    ld h, a
    ldh a, [$ffa3]
    ld l, a
    add 10
    ldh [$ffa3], a
    ld l, a
    ld a, [hl]
    ldh [$ff45], a
    ld a, l
    sub 9
    ld l, a
    ld a, [hli]
    ldh [$ff68], a
    ei
.wait
    ldh a, [$ff41]
    and 3
    jr nz, .wait
    REPT 8
        ld a, [hli]
        ldh [$ff69], a
    ENDR
    pop hl
    pop af
    reti
ENDC
ASSERT @ <= $1ff0
SECTION "Raster format", ROM0[$1ff7]
IF DEF(CH3)
    db 3
ELSE
    db 4
ENDC
ENDC
