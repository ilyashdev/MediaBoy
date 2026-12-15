; Native CGB. ROM0 $2000-$3fff contains 512 2bpp tiles.
; MBC5 banks 1..511 contain whole frames, $ff changes bank, $00 loops.
; $1ff0: audio enabled, bank low/high, address low/high, dictionary flag.
SECTION "Wave interrupt", ROM0[$48]
    jp Wave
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
ENDC
    ld a, $1c
    ldh [$ff8b], a
Restart:
    ld a, 1
    ldh [$ff83], a ; rewind audio only when first frame is presented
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
    jr z, .upload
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
ENDC
    call StartWave
.maps
    ldh a, [$ff88]
    and a
    jr z, .palette
IF DEF(V3)
    ldh a, [$ffa0]
    ldh [$ff51], a
    ldh a, [$ffa1]
ELSE
    ld a, $c8
    ldh [$ff51], a
    xor a
ENDC
    ldh [$ff52], a
    ldh a, [$ff89]
    ldh [$ff53], a
    ldh a, [$ff8a]
    ldh [$ff54], a
    ldh a, [$ff88]
    dec a
    ldh [$ff55], a
.palette
    ld a, $80
    ldh [$ff68], a
    REPT 64
        ld a, [hli]
        ldh [$ff69], a
    ENDR
IF DEF(V3)
    call ShowFX
ENDC
    ldh a, [$ff8b]
    and 4
    add a
IF DEF(V3)
    or $93
ELSE
    or $91
ENDC
    ldh [$ff40], a
    ldh a, [$ff81]
    dec a ; one Sync already required between map and tile uploads
    ld b, a
.hold
    dec b
    jp z, Frame
    call Sync
IF DEF(V3)
    call RepeatTop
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

Upload:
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
    ld a, $f6 ; period 266, allow for wave RAM reload during 38-line slot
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
    cp 88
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
    cp 88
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
SECTION "Wave dictionary", ROM0[$1000]
    ds 512, 0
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
    sub 88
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
    ld a, 88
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
    ; Sprite 0: OAM ($ce42..$ce45) and OBJ0 palette ($ce4a..$ce4f).
    bit 1, c
    jr z, .zeroObj0
    FOR i, 4
        ld a, [de]
        inc de
        ld [$ce42+i], a
    ENDR
    FOR i, 6
        ld a, [de]
        inc de
        ld [$ce4a+i], a
    ENDR
    jr .checkObj1
.zeroObj0
    xor a
    FOR i, 4
        ld [$ce42+i], a
    ENDR
    FOR i, 6
        ld [$ce4a+i], a
    ENDR
.checkObj1
    bit 2, c
    jr z, .zeroObj1
    FOR i, 4
        ld a, [de]
        inc de
        ld [$ce46+i], a
    ENDR
    FOR i, 6
        ld a, [de]
        inc de
        ld [$ce50+i], a
    ENDR
    jr .checkScroll
.zeroObj1
    xor a
    FOR i, 4
        ld [$ce46+i], a
    ENDR
    FOR i, 6
        ld [$ce50+i], a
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
    ld hl, $ce40
    ld a, [hli]
    ldh [$ff43], a
    ld a, [hli]
    ldh [$ff42], a
    FOR i, 8
        ld a, [hli]
        ld [$fe00+i], a
    ENDR
    FOR i, 2
        ld a, $82+i*8
        ldh [$ff6a], a
        REPT 6
            ld a, [hli]
            ldh [$ff6b], a
        ENDR
    ENDR
    ldh a, [$ffa2]
    xor 1
    ldh [$ffa2], a
ResetEvents:
    xor a
    ldh [$ffa3], a
    ld a, 3
    ldh [$ffa4], a
    ldh [$ff45], a
    ret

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
    ld l, $80
    ld a, $80
    ldh [$ff68], a
    REPT 64
        ld a, [hli]
        ldh [$ff69], a
    ENDR
    jp ResetEvents

Raster:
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
ASSERT @ <= $1ff0
SECTION "Raster format", ROM0[$1ff7]
    db 2
ENDC
