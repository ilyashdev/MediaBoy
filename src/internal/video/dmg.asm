; Native DMG. From src:
; ../player/rgbasm -o out/dmg.o internal/video/dmg.asm
; ../player/rgblink -o internal/video/dmg.bin out/dmg.o
; Shared cache $8800, private patterns $8000/$9000, maps $9800/$9c00.
; Each packet prepares the hidden page while playing the visible page's PCM.
SECTION "Entry", ROM0[$100]
    nop
    jp Start
    ds $150-@, 0
Start:
    di
    ld sp, $dfff
.wait
    ldh a, [$ff44]
    cp 144
    jr nz, .wait
    xor a
    ldh [$ff40], a
    ldh [$ff42], a
    ldh [$ff43], a
    ldh [$ff47], a
    ldh [$ff26], a
    ldh [$ff80], a ; 0 until first flip
    ld hl, $2000
    ld de, $8800
.copy
    ld a, [hli]
    ld [de], a
    inc de
    bit 4, d
    jr z, .copy
    ld a, $80
    ldh [$ff26], a
    ld a, $77
    ldh [$ff24], a
    ld a, $44
    ldh [$ff25], a
    ld a, $20
    ldh [$ff1c], a
    ld a, $89
    ldh [$ff40], a
    ld hl, $2800
    xor a
    ldh [$ff81], a
    ldh [$ff82], a
    jr Packet
Restart:
    xor a
    ldh [$ff81], a
    ldh [$ff82], a
Advance:
    ldh a, [$ff81]
    inc a
    ldh [$ff81], a
    jr nz, .bank
    ld a, 1
    ldh [$ff82], a
.bank
    ldh a, [$ff82]
    ld [$3000], a
    ldh a, [$ff81]
    ld [$2000], a
    ld hl, $4000
Packet:
    ld a, [hli]
    and a
    jr z, Restart
    cp 255
    jr z, Advance
    ldh [$ff83], a
    ldh a, [$ff40]
    bit 4, a
    ld de, $8000
    jr z, .refresh
    ld de, $9000
.refresh
    FOR line, 0, 4
        ld a, 1 + (line * 77) / 2
        call Chunk
    ENDR
.wait
    ldh a, [$ff44]
    cp 144
    jr nz, .wait
    ldh a, [$ff83]
    dec a
    ldh [$ff83], a
    jr nz, .refresh
    ld a, $e4
    ldh [$ff47], a
    ldh [$ff80], a
    ldh a, [$ff40]
    xor $18
    ldh [$ff40], a
    jr Packet

Chunk:
    ld c, a
.sync
    ldh a, [$ff44]
    cp c
    jr nz, .sync
    ld a, [$1ff0]
    and a
    jr z, .video
    ldh a, [$ff80]
    and a
    jr nz, .sound
    ld bc, 16
    add hl, bc
    jr .video
.sound
    xor a
    ldh [$ff1a], a
    FOR i, 16
        ld a, [hli]
        ldh [$ff30+i], a
    ENDR
    ld a, $80
    ldh [$ff1a], a
    ld a, $f6
    ldh [$ff1d], a
    ld a, $86
    ldh [$ff1e], a
.video
    ld a, [hli]
    and a
    ret z
    ld b, a
    bit 7, b
    jr z, .draw
    res 7, b
    bit 0, b
    jr z, .shared
    ldh a, [$ff40]
    bit 4, a
    ld de, $9800
    jr z, .draw
    ld de, $9c00
.draw
    ; Private counts are even in 8-byte units. Odd codes carry row masks.
    bit 0, b
    jr nz, .map
.tiles
    call WaitHBlank
    REPT 8
        ld a, [hli]
        ld [de], a
        inc de
    ENDR
    dec b
    jr nz, .tiles
    ret
.shared
    ; $80 | (count << 1), then count pairs of slot and 16 bytes.
    ; These chunks follow the map, so DE no longer needs to persist.
    ld a, [hli]
    swap a
    ld e, a
    and 7
    or $88
    ld d, a
    ld a, e
    and $f0
    ld e, a
    ld c, 2
.half
    call WaitHBlank
    REPT 8
        ld a, [hli]
        ld [de], a
        inc de
    ENDR
    dec b
    dec c
    jr nz, .half
    ld a, b
    and a
    jr nz, .shared
    ret
.map
    srl b
    ld c, 6
.row
    srl b
    jr nc, .skipRow
    REPT 2
        call WaitHBlank
        REPT 8
            ld a, [hli]
            ld [de], a
            inc de
        ENDR
    ENDR
    call WaitHBlank
    REPT 4
        ld a, [hli]
        ld [de], a
        inc de
    ENDR
    ld a, e
    add 12
    ld e, a
    jr nc, .next
    inc d
    jr .next
.skipRow
    ld a, e
    add 32
    ld e, a
    jr nc, .next
    inc d
.next
    dec c
    jr nz, .row
    ret
WaitHBlank:
    ; With SCX=0 and no window or sprites the return and eight
    ; writes fit in mode 0 plus the following mode 2.
.busy
    ldh a, [$ff41]
    and 3
    cp 3
    jr nz, .busy
.free
    ldh a, [$ff41]
    and 2
    jr nz, .free
    ret
SECTION "Compact DMG map", ROM0[$1ff1]
    db 3
SECTION "End", ROM0[$3fff]
    db 0

