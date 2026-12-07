"""SunBook plugin API v1. Python 3.9+, standard library only.

stdout is reserved for JSON-RPC. Use stderr for diagnostic logging.
Document edit offsets are UTF-8 bytes in the supplied immutable snapshot.
The host filters inherited environment variables and supplies disposable HOME
and TMPDIR directories. macOS denies networking unless declared in plugin.json.
"""
import json
import sys
import unicodedata

API_VERSION = 1
MAX_MESSAGE = 4 * 1024 * 1024
MAX_TERMINAL_TEXT = 256 * 1024
MAX_INLINE_COMPLETION_TEXT = 8 * 1024
MAX_INLINE_COMPLETION_LINES = 32
MAX_INLINE_COMPLETION_ITEMS = 3
MAX_POPOVER_TABS = 8
MAX_POPOVER_TITLE_BYTES = 120
MAX_POPOVER_TITLE_COLS = 80
MAX_POPOVER_SUBTITLE_BYTES = 160
MAX_POPOVER_SUBTITLE_COLS = 120
MAX_POPOVER_FOOTER_BYTES = 160
MAX_POPOVER_FOOTER_COLS = 120
MAX_POPOVER_TAB_ID_BYTES = 64
MAX_POPOVER_TAB_ID_COLS = 64
MAX_POPOVER_TAB_TITLE_BYTES = 96
MAX_POPOVER_TAB_TITLE_COLS = 24
MAX_POPOVER_TEXT = 256 * 1024
MAX_POPOVER_TOTAL_TEXT = 512 * 1024
STATUS_BAR_TONES = ("", "normal", "muted", "accent", "success", "warning", "danger")


_EXTENDED_PICTOGRAPHIC_RANGES = (
    (0x00A9, 0x00A9), (0x00AE, 0x00AE), (0x203C, 0x203C), (0x2049, 0x2049),
    (0x2122, 0x2122), (0x2139, 0x2139), (0x2194, 0x2199), (0x21A9, 0x21AA),
    (0x231A, 0x231B), (0x2328, 0x2328), (0x2388, 0x2388), (0x23CF, 0x23CF),
    (0x23E9, 0x23F3), (0x23F8, 0x23FA), (0x24C2, 0x24C2), (0x25AA, 0x25AB),
    (0x25B6, 0x25B6), (0x25C0, 0x25C0), (0x25FB, 0x25FE), (0x2600, 0x2605),
    (0x2607, 0x2612), (0x2614, 0x2685), (0x2690, 0x2705), (0x2708, 0x2712),
    (0x2714, 0x2714), (0x2716, 0x2716), (0x271D, 0x271D), (0x2721, 0x2721),
    (0x2728, 0x2728), (0x2733, 0x2734), (0x2744, 0x2744), (0x2747, 0x2747),
    (0x274C, 0x274C), (0x274E, 0x274E), (0x2753, 0x2755), (0x2757, 0x2757),
    (0x2763, 0x2767), (0x2795, 0x2797), (0x27A1, 0x27A1), (0x27B0, 0x27B0),
    (0x27BF, 0x27BF), (0x2934, 0x2935), (0x2B05, 0x2B07), (0x2B1B, 0x2B1C),
    (0x2B50, 0x2B50), (0x2B55, 0x2B55), (0x3030, 0x3030), (0x303D, 0x303D),
    (0x3297, 0x3297), (0x3299, 0x3299), (0x1F000, 0x1F0FF), (0x1F10D, 0x1F10F),
    (0x1F12F, 0x1F12F), (0x1F16C, 0x1F171), (0x1F17E, 0x1F17F), (0x1F18E, 0x1F18E),
    (0x1F191, 0x1F19A), (0x1F1AD, 0x1F1E5), (0x1F201, 0x1F20F), (0x1F21A, 0x1F21A),
    (0x1F22F, 0x1F22F), (0x1F232, 0x1F23A), (0x1F23C, 0x1F23F), (0x1F249, 0x1F3FA),
    (0x1F400, 0x1F53D), (0x1F546, 0x1F64F), (0x1F680, 0x1F6FF), (0x1F774, 0x1F77F),
    (0x1F7D5, 0x1F7FF), (0x1F80C, 0x1F80F), (0x1F848, 0x1F84F), (0x1F85A, 0x1F85F),
    (0x1F888, 0x1F88F), (0x1F8AE, 0x1F8FF), (0x1F90C, 0x1F93A), (0x1F93C, 0x1F945),
    (0x1F947, 0x1FAFF), (0x1FC00, 0x1FFFD),
)

_EMOJI_PRESENTATION_RANGES = (
    (0x231A, 0x231B), (0x23E9, 0x23EC), (0x23F0, 0x23F0), (0x23F3, 0x23F3),
    (0x25FD, 0x25FE), (0x2614, 0x2615), (0x2648, 0x2653), (0x267F, 0x267F),
    (0x2693, 0x2693), (0x26A1, 0x26A1), (0x26AA, 0x26AB), (0x26BD, 0x26BE),
    (0x26C4, 0x26C5), (0x26CE, 0x26CE), (0x26D4, 0x26D4), (0x26EA, 0x26EA),
    (0x26F2, 0x26F3), (0x26F5, 0x26F5), (0x26FA, 0x26FA), (0x26FD, 0x26FD),
    (0x2705, 0x2705), (0x270A, 0x270B), (0x2728, 0x2728), (0x274C, 0x274C),
    (0x274E, 0x274E), (0x2753, 0x2755), (0x2757, 0x2757), (0x2795, 0x2797),
    (0x27B0, 0x27B0), (0x27BF, 0x27BF), (0x2B1B, 0x2B1C), (0x2B50, 0x2B50),
    (0x2B55, 0x2B55), (0x1F004, 0x1F004), (0x1F0CF, 0x1F0CF), (0x1F18E, 0x1F18E),
    (0x1F191, 0x1F19A), (0x1F1E6, 0x1F1FF), (0x1F201, 0x1F201), (0x1F21A, 0x1F21A),
    (0x1F22F, 0x1F22F), (0x1F232, 0x1F236), (0x1F238, 0x1F23A), (0x1F250, 0x1F251),
    (0x1F300, 0x1F320), (0x1F32D, 0x1F335), (0x1F337, 0x1F37C), (0x1F37E, 0x1F393),
    (0x1F3A0, 0x1F3CA), (0x1F3CF, 0x1F3D3), (0x1F3E0, 0x1F3F0), (0x1F3F4, 0x1F3F4),
    (0x1F3F8, 0x1F43E), (0x1F440, 0x1F440), (0x1F442, 0x1F4FC), (0x1F4FF, 0x1F53D),
    (0x1F54B, 0x1F54E), (0x1F550, 0x1F567), (0x1F57A, 0x1F57A), (0x1F595, 0x1F596),
    (0x1F5A4, 0x1F5A4), (0x1F5FB, 0x1F64F), (0x1F680, 0x1F6C5), (0x1F6CC, 0x1F6CC),
    (0x1F6D0, 0x1F6D2), (0x1F6D5, 0x1F6D7), (0x1F6DC, 0x1F6DF), (0x1F6EB, 0x1F6EC),
    (0x1F6F4, 0x1F6FC), (0x1F7E0, 0x1F7EB), (0x1F7F0, 0x1F7F0), (0x1F90C, 0x1F93A),
    (0x1F93C, 0x1F945), (0x1F947, 0x1F9FF), (0x1FA70, 0x1FA7C), (0x1FA80, 0x1FA88),
    (0x1FA90, 0x1FABD), (0x1FABF, 0x1FAC5), (0x1FACE, 0x1FADB), (0x1FAE0, 0x1FAE8),
    (0x1FAF0, 0x1FAF8),
)

_EAST_ASIAN_WIDE_RANGES = (
    (0x1100, 0x115F), (0x231A, 0x231B), (0x2329, 0x232A), (0x23E9, 0x23EC),
    (0x23F0, 0x23F0), (0x23F3, 0x23F3), (0x25FD, 0x25FE), (0x2614, 0x2615),
    (0x2648, 0x2653), (0x267F, 0x267F), (0x2693, 0x2693), (0x26A1, 0x26A1),
    (0x26AA, 0x26AB), (0x26BD, 0x26BE), (0x26C4, 0x26C5), (0x26CE, 0x26CE),
    (0x26D4, 0x26D4), (0x26EA, 0x26EA), (0x26F2, 0x26F3), (0x26F5, 0x26F5),
    (0x26FA, 0x26FA), (0x26FD, 0x26FD), (0x2705, 0x2705), (0x270A, 0x270B),
    (0x2728, 0x2728), (0x274C, 0x274C), (0x274E, 0x274E), (0x2753, 0x2755),
    (0x2757, 0x2757), (0x2795, 0x2797), (0x27B0, 0x27B0), (0x27BF, 0x27BF),
    (0x2B1B, 0x2B1C), (0x2B50, 0x2B50), (0x2B55, 0x2B55), (0x2E80, 0x2E99),
    (0x2E9B, 0x2EF3), (0x2F00, 0x2FD5), (0x2FF0, 0x2FFB), (0x3000, 0x303E),
    (0x3041, 0x3096), (0x3099, 0x30FF), (0x3105, 0x312F), (0x3131, 0x318E),
    (0x3190, 0x31E3), (0x31F0, 0x321E), (0x3220, 0x3247), (0x3250, 0x4DBF),
    (0x4E00, 0xA48C), (0xA490, 0xA4C6), (0xA960, 0xA97C), (0xAC00, 0xD7A3),
    (0xF900, 0xFAFF), (0xFE10, 0xFE19), (0xFE30, 0xFE52), (0xFE54, 0xFE66),
    (0xFE68, 0xFE6B), (0xFF01, 0xFF60), (0xFFE0, 0xFFE6), (0x16FE0, 0x16FE4),
    (0x16FF0, 0x16FF1), (0x17000, 0x187F7), (0x18800, 0x18CD5), (0x18D00, 0x18D08),
    (0x1AFF0, 0x1AFF3), (0x1AFF5, 0x1AFFB), (0x1AFFD, 0x1AFFE), (0x1B000, 0x1B122),
    (0x1B132, 0x1B132), (0x1B150, 0x1B152), (0x1B155, 0x1B155), (0x1B164, 0x1B167),
    (0x1B170, 0x1B2FB), (0x1F004, 0x1F004), (0x1F0CF, 0x1F0CF), (0x1F18E, 0x1F18E),
    (0x1F191, 0x1F19A), (0x1F200, 0x1F202), (0x1F210, 0x1F23B), (0x1F240, 0x1F248),
    (0x1F250, 0x1F251), (0x1F260, 0x1F265), (0x1F300, 0x1F320), (0x1F32D, 0x1F335),
    (0x1F337, 0x1F37C), (0x1F37E, 0x1F393), (0x1F3A0, 0x1F3CA), (0x1F3CF, 0x1F3D3),
    (0x1F3E0, 0x1F3F0), (0x1F3F4, 0x1F3F4), (0x1F3F8, 0x1F43E), (0x1F440, 0x1F440),
    (0x1F442, 0x1F4FC), (0x1F4FF, 0x1F53D), (0x1F54B, 0x1F54E), (0x1F550, 0x1F567),
    (0x1F57A, 0x1F57A), (0x1F595, 0x1F596), (0x1F5A4, 0x1F5A4), (0x1F5FB, 0x1F64F),
    (0x1F680, 0x1F6C5), (0x1F6CC, 0x1F6CC), (0x1F6D0, 0x1F6D2), (0x1F6D5, 0x1F6D7),
    (0x1F6DC, 0x1F6DF), (0x1F6EB, 0x1F6EC), (0x1F6F4, 0x1F6FC), (0x1F7E0, 0x1F7EB),
    (0x1F7F0, 0x1F7F0), (0x1F90C, 0x1F93A), (0x1F93C, 0x1F945), (0x1F947, 0x1F9FF),
    (0x1FA70, 0x1FA7C), (0x1FA80, 0x1FA88), (0x1FA90, 0x1FABD), (0x1FABF, 0x1FAC5),
    (0x1FACE, 0x1FADB), (0x1FAE0, 0x1FAE8), (0x1FAF0, 0x1FAF8), (0x20000, 0x2FFFD),
    (0x30000, 0x3FFFD),
)

_EXTEND_RANGES = (
    (0x0300, 0x036F), (0x0483, 0x0489), (0x0591, 0x05BD), (0x05BF, 0x05BF),
    (0x05C1, 0x05C2), (0x05C4, 0x05C5), (0x05C7, 0x05C7), (0x0610, 0x061A),
    (0x064B, 0x065F), (0x0670, 0x0670), (0x06D6, 0x06DC), (0x06DF, 0x06E4),
    (0x06E7, 0x06E8), (0x06EA, 0x06ED), (0x0711, 0x0711), (0x0730, 0x074A),
    (0x07A6, 0x07B0), (0x07EB, 0x07F3), (0x07FD, 0x07FD), (0x0816, 0x0819),
    (0x081B, 0x0823), (0x0825, 0x0827), (0x0829, 0x082D), (0x0859, 0x085B),
    (0x0898, 0x089F), (0x08CA, 0x08E1), (0x08E3, 0x0902), (0x093A, 0x093A),
    (0x093C, 0x093C), (0x0941, 0x0948), (0x094D, 0x094D), (0x0951, 0x0957),
    (0x0962, 0x0963), (0x0981, 0x0981), (0x09BC, 0x09BC), (0x09BE, 0x09BE),
    (0x09C1, 0x09C4), (0x09CD, 0x09CD), (0x09D7, 0x09D7), (0x09E2, 0x09E3),
    (0x09FE, 0x09FE), (0x0A01, 0x0A02), (0x0A3C, 0x0A3C), (0x0A41, 0x0A42),
    (0x0A47, 0x0A48), (0x0A4B, 0x0A4D), (0x0A51, 0x0A51), (0x0A70, 0x0A71),
    (0x0A75, 0x0A75), (0x0A81, 0x0A82), (0x0ABC, 0x0ABC), (0x0AC1, 0x0AC5),
    (0x0AC7, 0x0AC8), (0x0ACD, 0x0ACD), (0x0AE2, 0x0AE3), (0x0AFA, 0x0AFF),
    (0x0B01, 0x0B01), (0x0B3C, 0x0B3C), (0x0B3E, 0x0B3F), (0x0B41, 0x0B44),
    (0x0B4D, 0x0B4D), (0x0B55, 0x0B57), (0x0B62, 0x0B63), (0x0B82, 0x0B82),
    (0x0BBE, 0x0BBE), (0x0BC0, 0x0BC0), (0x0BCD, 0x0BCD), (0x0BD7, 0x0BD7),
    (0x0C00, 0x0C00), (0x0C04, 0x0C04), (0x0C3C, 0x0C3C), (0x0C3E, 0x0C40),
    (0x0C46, 0x0C48), (0x0C4A, 0x0C4D), (0x0C55, 0x0C56), (0x0C62, 0x0C63),
    (0x0C81, 0x0C81), (0x0CBC, 0x0CBC), (0x0CBF, 0x0CBF), (0x0CC2, 0x0CC2),
    (0x0CC6, 0x0CC6), (0x0CCC, 0x0CCD), (0x0CD5, 0x0CD6), (0x0CE2, 0x0CE3),
    (0x0D00, 0x0D01), (0x0D3B, 0x0D3C), (0x0D3E, 0x0D3E), (0x0D41, 0x0D44),
    (0x0D4D, 0x0D4D), (0x0D57, 0x0D57), (0x0D62, 0x0D63), (0x0D81, 0x0D81),
    (0x0DCA, 0x0DCA), (0x0DCF, 0x0DCF), (0x0DD2, 0x0DD4), (0x0DD6, 0x0DD6),
    (0x0DDF, 0x0DDF), (0x0E31, 0x0E31), (0x0E34, 0x0E3A), (0x0E47, 0x0E4E),
    (0x0EB1, 0x0EB1), (0x0EB4, 0x0EBC), (0x0EC8, 0x0ECE), (0x0F18, 0x0F19),
    (0x0F35, 0x0F35), (0x0F37, 0x0F37), (0x0F39, 0x0F39), (0x0F71, 0x0F7E),
    (0x0F80, 0x0F84), (0x0F86, 0x0F87), (0x0F8D, 0x0F97), (0x0F99, 0x0FBC),
    (0x0FC6, 0x0FC6), (0x102D, 0x1030), (0x1032, 0x1037), (0x1039, 0x103A),
    (0x103D, 0x103E), (0x1058, 0x1059), (0x105E, 0x1060), (0x1071, 0x1074),
    (0x1082, 0x1082), (0x1085, 0x1086), (0x108D, 0x108D), (0x109D, 0x109D),
    (0x135D, 0x135F), (0x1712, 0x1714), (0x1732, 0x1733), (0x1752, 0x1753),
    (0x1772, 0x1773), (0x17B4, 0x17B5), (0x17B7, 0x17BD), (0x17C6, 0x17C6),
    (0x17C9, 0x17D3), (0x17DD, 0x17DD), (0x180B, 0x180D), (0x180F, 0x180F),
    (0x1885, 0x1886), (0x18A9, 0x18A9), (0x1920, 0x1922), (0x1927, 0x1928),
    (0x1932, 0x1932), (0x1939, 0x193B), (0x1A17, 0x1A18), (0x1A1B, 0x1A1B),
    (0x1A56, 0x1A56), (0x1A58, 0x1A5E), (0x1A60, 0x1A60), (0x1A62, 0x1A62),
    (0x1A65, 0x1A6C), (0x1A73, 0x1A7C), (0x1A7F, 0x1A7F), (0x1AB0, 0x1ACE),
    (0x1B00, 0x1B03), (0x1B34, 0x1B3A), (0x1B3C, 0x1B3C), (0x1B42, 0x1B42),
    (0x1B6B, 0x1B73), (0x1B80, 0x1B81), (0x1BA2, 0x1BA5), (0x1BA8, 0x1BA9),
    (0x1BAB, 0x1BAD), (0x1BE6, 0x1BE6), (0x1BE8, 0x1BE9), (0x1BED, 0x1BED),
    (0x1BEF, 0x1BF1), (0x1C2C, 0x1C33), (0x1C36, 0x1C37), (0x1CD0, 0x1CD2),
    (0x1CD4, 0x1CE0), (0x1CE2, 0x1CE8), (0x1CED, 0x1CED), (0x1CF4, 0x1CF4),
    (0x1CF8, 0x1CF9), (0x1DC0, 0x1DFF), (0x200C, 0x200C), (0x20D0, 0x20F0),
    (0x2CEF, 0x2CF1), (0x2D7F, 0x2D7F), (0x2DE0, 0x2DFF), (0x302A, 0x302F),
    (0x3099, 0x309A), (0xA66F, 0xA672), (0xA674, 0xA67D), (0xA69E, 0xA69F),
    (0xA6F0, 0xA6F1), (0xA802, 0xA802), (0xA806, 0xA806), (0xA80B, 0xA80B),
    (0xA825, 0xA826), (0xA82C, 0xA82C), (0xA8C4, 0xA8C5), (0xA8E0, 0xA8F1),
    (0xA8FF, 0xA8FF), (0xA926, 0xA92D), (0xA947, 0xA951), (0xA980, 0xA982),
    (0xA9B3, 0xA9B3), (0xA9B6, 0xA9B9), (0xA9BC, 0xA9BD), (0xA9E5, 0xA9E5),
    (0xAA29, 0xAA2E), (0xAA31, 0xAA32), (0xAA35, 0xAA36), (0xAA43, 0xAA43),
    (0xAA4C, 0xAA4C), (0xAA7C, 0xAA7C), (0xAAB0, 0xAAB0), (0xAAB2, 0xAAB4),
    (0xAAB7, 0xAAB8), (0xAABE, 0xAABF), (0xAAC1, 0xAAC1), (0xAAEC, 0xAAED),
    (0xAAF6, 0xAAF6), (0xABE5, 0xABE5), (0xABE8, 0xABE8), (0xABED, 0xABED),
    (0xFB1E, 0xFB1E), (0xFE00, 0xFE0F), (0xFE20, 0xFE2F), (0xFF9E, 0xFF9F),
    (0x101FD, 0x101FD), (0x102E0, 0x102E0), (0x10376, 0x1037A), (0x10A01, 0x10A03),
    (0x10A05, 0x10A06), (0x10A0C, 0x10A0F), (0x10A38, 0x10A3A), (0x10A3F, 0x10A3F),
    (0x10AE5, 0x10AE6), (0x10D24, 0x10D27), (0x10EAB, 0x10EAC), (0x10EFD, 0x10EFF),
    (0x10F46, 0x10F50), (0x10F82, 0x10F85), (0x11001, 0x11001), (0x11038, 0x11046),
    (0x11070, 0x11070), (0x11073, 0x11074), (0x1107F, 0x11081), (0x110B3, 0x110B6),
    (0x110B9, 0x110BA), (0x110C2, 0x110C2), (0x11100, 0x11102), (0x11127, 0x1112B),
    (0x1112D, 0x11134), (0x11173, 0x11173), (0x11180, 0x11181), (0x111B6, 0x111BE),
    (0x111C9, 0x111CC), (0x111CF, 0x111CF), (0x1122F, 0x11231), (0x11234, 0x11234),
    (0x11236, 0x11237), (0x1123E, 0x1123E), (0x11241, 0x11241), (0x112DF, 0x112DF),
    (0x112E3, 0x112EA), (0x11300, 0x11301), (0x1133B, 0x1133C), (0x1133E, 0x1133E),
    (0x11340, 0x11340), (0x11357, 0x11357), (0x11366, 0x1136C), (0x11370, 0x11374),
    (0x11438, 0x1143F), (0x11442, 0x11444), (0x11446, 0x11446), (0x1145E, 0x1145E),
    (0x114B0, 0x114B0), (0x114B3, 0x114B8), (0x114BA, 0x114BA), (0x114BD, 0x114BD),
    (0x114BF, 0x114C0), (0x114C2, 0x114C3), (0x115AF, 0x115AF), (0x115B2, 0x115B5),
    (0x115BC, 0x115BD), (0x115BF, 0x115C0), (0x115DC, 0x115DD), (0x11633, 0x1163A),
    (0x1163D, 0x1163D), (0x1163F, 0x11640), (0x116AB, 0x116AB), (0x116AD, 0x116AD),
    (0x116B0, 0x116B5), (0x116B7, 0x116B7), (0x1171D, 0x1171F), (0x11722, 0x11725),
    (0x11727, 0x1172B), (0x1182F, 0x11837), (0x11839, 0x1183A), (0x11930, 0x11930),
    (0x1193B, 0x1193C), (0x1193E, 0x1193E), (0x11943, 0x11943), (0x119D4, 0x119D7),
    (0x119DA, 0x119DB), (0x119E0, 0x119E0), (0x11A01, 0x11A0A), (0x11A33, 0x11A38),
    (0x11A3B, 0x11A3E), (0x11A47, 0x11A47), (0x11A51, 0x11A56), (0x11A59, 0x11A5B),
    (0x11A8A, 0x11A96), (0x11A98, 0x11A99), (0x11C30, 0x11C36), (0x11C38, 0x11C3D),
    (0x11C3F, 0x11C3F), (0x11C92, 0x11CA7), (0x11CAA, 0x11CB0), (0x11CB2, 0x11CB3),
    (0x11CB5, 0x11CB6), (0x11D31, 0x11D36), (0x11D3A, 0x11D3A), (0x11D3C, 0x11D3D),
    (0x11D3F, 0x11D45), (0x11D47, 0x11D47), (0x11D90, 0x11D91), (0x11D95, 0x11D95),
    (0x11D97, 0x11D97), (0x11EF3, 0x11EF4), (0x11F00, 0x11F01), (0x11F36, 0x11F3A),
    (0x11F40, 0x11F40), (0x11F42, 0x11F42), (0x13440, 0x13440), (0x13447, 0x13455),
    (0x16AF0, 0x16AF4), (0x16B30, 0x16B36), (0x16F4F, 0x16F4F), (0x16F8F, 0x16F92),
    (0x16FE4, 0x16FE4), (0x1BC9D, 0x1BC9E), (0x1CF00, 0x1CF2D), (0x1CF30, 0x1CF46),
    (0x1D165, 0x1D165), (0x1D167, 0x1D169), (0x1D16E, 0x1D172), (0x1D17B, 0x1D182),
    (0x1D185, 0x1D18B), (0x1D1AA, 0x1D1AD), (0x1D242, 0x1D244), (0x1DA00, 0x1DA36),
    (0x1DA3B, 0x1DA6C), (0x1DA75, 0x1DA75), (0x1DA84, 0x1DA84), (0x1DA9B, 0x1DA9F),
    (0x1DAA1, 0x1DAAF), (0x1E000, 0x1E006), (0x1E008, 0x1E018), (0x1E01B, 0x1E021),
    (0x1E023, 0x1E024), (0x1E026, 0x1E02A), (0x1E08F, 0x1E08F), (0x1E130, 0x1E136),
    (0x1E2AE, 0x1E2AE), (0x1E2EC, 0x1E2EF), (0x1E4EC, 0x1E4EF), (0x1E8D0, 0x1E8D6),
    (0x1E944, 0x1E94A), (0x1F3FB, 0x1F3FF), (0xE0020, 0xE007F), (0xE0100, 0xE01EF),
)

_ZERO_WIDTH_CONTROL_RANGES = (
    (0x0000, 0x001F), (0x007F, 0x009F), (0x00AD, 0x00AD), (0x061C, 0x061C),
    (0x180E, 0x180E), (0x200B, 0x200B), (0x200D, 0x200F), (0x2028, 0x202E),
    (0x2060, 0x206F), (0xFEFF, 0xFEFF), (0xFFF0, 0xFFFB), (0x13430, 0x1343F),
    (0x1BCA0, 0x1BCA3), (0x1D173, 0x1D17A), (0xE0000, 0xE001F), (0xE0080, 0xE00FF),
    (0xE01F0, 0xE0FFF),
)


def _in_ranges(cp, ranges):
    lo, hi = 0, len(ranges) - 1
    while lo <= hi:
        mid = (lo + hi) >> 1
        start, end = ranges[mid]
        if cp < start:
            hi = mid - 1
        elif cp > end:
            lo = mid + 1
        else:
            return True
    return False


def _is_extend_cp(cp):
    return _in_ranges(cp, _EXTEND_RANGES)


def _is_zero_width_control_cp(cp):
    return _in_ranges(cp, _ZERO_WIDTH_CONTROL_RANGES)


def _is_regional_indicator(cp):
    return 0x1F1E6 <= cp <= 0x1F1FF


def _is_hangul_l(cp):
    return (0x1100 <= cp <= 0x115F) or (0xA960 <= cp <= 0xA97C)


def _is_hangul_v(cp):
    return (0x1160 <= cp <= 0x11A7) or (0xD7B0 <= cp <= 0xD7C6)


def _is_hangul_t(cp):
    return (0x11A8 <= cp <= 0x11FF) or (0xD7CB <= cp <= 0xD7FB)


def _is_hangul_lv(cp):
    return 0xAC00 <= cp <= 0xD7A3 and (cp - 0xAC00) % 28 == 0


def _is_hangul_lvt(cp):
    return 0xAC00 <= cp <= 0xD7A3 and (cp - 0xAC00) % 28 != 0


def _display_width(value):
    width = 0
    n = len(value)
    i = 0
    while i < n:
        cp0 = ord(value[i])
        i += 1
        if _is_extend_cp(cp0) or _is_zero_width_control_cp(cp0):
            continue
        if _is_regional_indicator(cp0):
            if i < n and _is_regional_indicator(ord(value[i])):
                i += 1
            while i < n and _is_extend_cp(ord(value[i])):
                i += 1
            width += 2
            continue
        if _in_ranges(cp0, _EXTENDED_PICTOGRAPHIC_RANGES):
            w = 2 if _in_ranges(cp0, _EMOJI_PRESENTATION_RANGES) else 1
            while i < n and _is_extend_cp(ord(value[i])):
                cp = ord(value[i])
                if cp == 0xFE0E:
                    w = 1
                elif cp == 0xFE0F:
                    w = 2
                i += 1
            width += w
            continue
        if _is_hangul_l(cp0):
            while i < n and _is_hangul_l(ord(value[i])):
                i += 1
            if i < n:
                cp = ord(value[i])
                if _is_hangul_lv(cp):
                    i += 1
                    while i < n and _is_hangul_v(ord(value[i])):
                        i += 1
                    while i < n and _is_hangul_t(ord(value[i])):
                        i += 1
                elif _is_hangul_lvt(cp):
                    i += 1
                    while i < n and _is_hangul_t(ord(value[i])):
                        i += 1
                elif _is_hangul_v(cp):
                    while i < n and _is_hangul_v(ord(value[i])):
                        i += 1
                    while i < n and _is_hangul_t(ord(value[i])):
                        i += 1
            while i < n and _is_extend_cp(ord(value[i])):
                i += 1
            width += 2
            continue
        if cp0 == 0x2E3A:
            w = 3
        elif cp0 == 0x2E3B:
            w = 4
        elif _in_ranges(cp0, _EAST_ASIAN_WIDE_RANGES):
            w = 2
        else:
            w = 1
        while i < n and _is_extend_cp(ord(value[i])):
            i += 1
        width += w
    return width


def _valid_status_bar_text(value, max_bytes, max_cols=None):
    if not isinstance(value, str) or len(value.encode("utf-8")) > max_bytes:
        return False
    for ch in value:
        cat = unicodedata.category(ch)
        if cat in ("Cc", "Cf"):
            return False
    if max_cols is not None and _display_width(value) > max_cols:
        return False
    return True


def _valid_inline_completion_text(value):
    if not isinstance(value, str) or "\0" in value:
        return False
    normalized = value.replace("\r\n", "\n").replace("\r", "\n")
    if len(normalized.encode("utf-8")) > MAX_INLINE_COMPLETION_TEXT:
        return False
    if normalized.count("\n") + 1 > MAX_INLINE_COMPLETION_LINES:
        return False
    for ch in normalized:
        cat = unicodedata.category(ch)
        if cat == "Cf":
            return False
        if cat == "Cc" and ch not in ("\n", "\t"):
            return False
    return True


class PluginError(Exception):
    def __init__(self, message, code=-32000):
        super().__init__(message)
        self.code = code


def selected_text(document, selection):
    raw = document["text"].encode("utf-8")
    start, end = sorted((selection["anchor"], selection["head"]))
    if start < 0 or end > len(raw):
        raise PluginError("Selection outside document")
    return raw[start:end].decode("utf-8"), start, end


class Plugin:
    def __init__(self, commands):
        self.commands = commands
        self.initialized = False
        self.capabilities = set()
        self.settings = {}
        self.terminals = []
        self.inline_completion = None
        self.workspace = None
        self.host_metrics = None
        self.host_metrics_error = ""
        self.network_proxy = ""
        self.manual_refresh = False

    def dispatch(self, method, params):
        if method == "initialize":
            if params.get("protocolVersion") != API_VERSION:
                raise PluginError("Unsupported protocol", -32602)
            self.initialized = True
            self.capabilities = set(params.get("capabilities", []))
            return {"protocolVersion": API_VERSION}
        if not self.initialized:
            raise PluginError("Initialize first", -32002)
        if method == "ping":
            return {}
        if method == "execute":
            command = params.get("command")
            if command not in self.commands:
                raise PluginError("Unknown command", -32601)
            settings = params.get("settings", {})
            if not isinstance(settings, dict):
                raise PluginError("settings must be an object", -32602)
            terminals = params.get("terminals", [])
            if not isinstance(terminals, list) or any(not isinstance(item, dict) for item in terminals):
                raise PluginError("terminals must be an array of objects", -32602)
            inline_ctx = params.get("inlineCompletion")
            if inline_ctx is not None and not isinstance(inline_ctx, dict):
                raise PluginError("inlineCompletion must be an object", -32602)
            workspace_ctx = params.get("workspace")
            if workspace_ctx is not None and not isinstance(workspace_ctx, dict):
                raise PluginError("workspace must be an object", -32602)
            host_metrics = params.get("hostMetrics")
            if host_metrics is not None and not isinstance(host_metrics, dict):
                raise PluginError("hostMetrics must be an object", -32602)
            host_metrics_error = params.get("hostMetricsError", "")
            if host_metrics_error is not None and not isinstance(host_metrics_error, str):
                raise PluginError("hostMetricsError must be a string", -32602)
            network_proxy = params.get("networkProxy", "")
            if network_proxy is not None and not isinstance(network_proxy, str):
                raise PluginError("networkProxy must be a string", -32602)
            manual_refresh = params.get("manualRefresh", False)
            if manual_refresh is not None and type(manual_refresh) is not bool:
                raise PluginError("manualRefresh must be a boolean", -32602)
            self.settings = dict(settings)
            self.terminals = [dict(item) for item in terminals]
            self.inline_completion = dict(inline_ctx) if inline_ctx is not None else None
            self.workspace = dict(workspace_ctx) if workspace_ctx is not None else None
            self.host_metrics = dict(host_metrics) if host_metrics is not None else None
            self.host_metrics_error = host_metrics_error or ""
            self.network_proxy = network_proxy or ""
            self.manual_refresh = bool(manual_refresh)
            result = self.commands[command](params.get("document"))
            if not isinstance(result, dict):
                raise PluginError("Command must return a result object")
            if "pending" in result and type(result["pending"]) is not bool:
                raise PluginError("pending must be a boolean")
            for key, limit in (("title", 200), ("message", 4096), ("body", 256 * 1024)):
                if key in result and (not isinstance(result[key], str)
                                      or len(result[key].encode("utf-8")) > limit):
                    raise PluginError(f"{key} exceeds the host's text limit")
            if "edits" in result and (not isinstance(result["edits"], list)
                                      or len(result["edits"]) > 10000):
                raise PluginError("edits must be an array of at most 10000 changes")
            if "preview" in result:
                preview = result["preview"]
                if "preview.markdown" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports split Markdown previews.")
                if isinstance(preview, dict) and preview.get("mode") == "static":
                    if "preview.markdown.static" not in self.capabilities:
                        raise PluginError("Update SunBook to support read-only explanation splits.")
                    if result.get("edits"):
                        raise PluginError("Static previews cannot propose document edits")
                if (not isinstance(preview, dict) or preview.get("mode", "") not in ("", "static") or preview.get("kind") != "markdown"
                        or not isinstance(preview.get("text"), str)
                        or len(preview["text"].encode("utf-8")) > 1024 * 1024
                        or "\0" in preview["text"]):
                    raise PluginError("preview must contain Markdown text up to 1 MiB without NUL")
            if "popover" in result:
                pop = result["popover"]
                if "popover.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports floating plugin popovers.")
                if (result.get("edits") or result.get("preview") is not None
                        or result.get("terminal") is not None or result.get("inlineCompletion") is not None):
                    raise PluginError("Popover cannot be combined with edits, preview, terminal or inlineCompletion")
                if not isinstance(pop, dict):
                    raise PluginError("popover must be an object")
                if pop.get("anchor", "") not in ("", "statusBar"):
                    raise PluginError("popover.anchor must be statusBar")
                for field, limit, max_cols in (
                    ("title", MAX_POPOVER_TITLE_BYTES, MAX_POPOVER_TITLE_COLS),
                    ("subtitle", MAX_POPOVER_SUBTITLE_BYTES, MAX_POPOVER_SUBTITLE_COLS),
                    ("footer", MAX_POPOVER_FOOTER_BYTES, MAX_POPOVER_FOOTER_COLS),
                ):
                    val = pop.get(field)
                    if val is not None and not _valid_status_bar_text(val, limit, max_cols):
                        raise PluginError(
                            f"popover.{field} must be single-line UTF-8 up to {limit} bytes and {max_cols} columns without control characters"
                        )
                for field, upper in (("width", 120), ("maxHeight", 60), ("refreshSeconds", 300)):
                    val = pop.get(field)
                    if val is not None and (type(val) is not int or not 0 <= val <= upper):
                        raise PluginError(f"popover.{field} must be an integer between 0 and {upper}")
                tabs = pop.get("tabs")
                if tabs is not None:
                    if not isinstance(tabs, list) or len(tabs) > MAX_POPOVER_TABS:
                        raise PluginError(f"popover.tabs must be an array of at most {MAX_POPOVER_TABS} entries")
                    seen_ids = set()
                    total_bytes = 0
                    for tab in tabs:
                        if not isinstance(tab, dict):
                            raise PluginError("popover.tabs entries must be objects")
                        tid = tab.get("id")
                        ttitle = tab.get("title")
                        ttext = tab.get("text")
                        if not isinstance(tid, str) or not tid.strip() or not _valid_status_bar_text(tid, MAX_POPOVER_TAB_ID_BYTES, MAX_POPOVER_TAB_ID_COLS) or tid in seen_ids:
                            raise PluginError("popover.tabs contains an invalid or duplicate tab id")
                        seen_ids.add(tid)
                        if not isinstance(ttitle, str) or not ttitle.strip() or not _valid_status_bar_text(ttitle, MAX_POPOVER_TAB_TITLE_BYTES, MAX_POPOVER_TAB_TITLE_COLS):
                            raise PluginError(
                                f"popover.tabs title must be non-empty single-line UTF-8 up to {MAX_POPOVER_TAB_TITLE_BYTES} bytes and {MAX_POPOVER_TAB_TITLE_COLS} columns"
                            )
                        if tab.get("kind", "") not in ("", "markdown"):
                            raise PluginError("popover.tabs kind must be markdown")
                        if (not isinstance(ttext, str)
                                or len(ttext.encode("utf-8")) > MAX_POPOVER_TEXT
                                or "\0" in ttext):
                            raise PluginError("popover.tabs text must be UTF-8 up to 256 KiB without NUL")
                        total_bytes += len(ttext.encode("utf-8"))
                        if total_bytes > MAX_POPOVER_TOTAL_TEXT:
                            raise PluginError("popover.tabs total text exceeds 512 KiB")
                    active_tab = pop.get("activeTab")
                    if active_tab is not None and active_tab != "" and active_tab not in seen_ids:
                        raise PluginError("popover.activeTab does not match any tab id")
                if not tabs:
                    if pop.get("kind", "") not in ("", "markdown"):
                        raise PluginError("popover.kind must be markdown")
                    ptext = pop.get("text", "")
                    if (not isinstance(ptext, str)
                            or len(ptext.encode("utf-8")) > MAX_POPOVER_TEXT
                            or "\0" in ptext):
                        raise PluginError("popover.text must be UTF-8 up to 256 KiB without NUL")
                    if pop.get("activeTab"):
                        raise PluginError("popover.activeTab requires tabs")
            if "terminal" in result:
                terminal = result["terminal"]
                if "terminal.write.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports sending text to terminals.")
                if result.get("edits") or result.get("preview") is not None:
                    raise PluginError("Terminal actions cannot be combined with document edits or previews")
                if not isinstance(terminal, dict):
                    raise PluginError("terminal must be an object")
                text = terminal.get("text")
                if (not isinstance(text, str) or not text
                        or len(text.encode("utf-8")) > MAX_TERMINAL_TEXT
                        or "\0" in text):
                    raise PluginError("terminal.text must be non-empty UTF-8 text up to 256 KiB without NUL")
                agent_text = terminal.get("agentText")
                if agent_text is not None and (not isinstance(agent_text, str)
                                               or len(agent_text.encode("utf-8")) > MAX_TERMINAL_TEXT
                                               or "\0" in agent_text):
                    raise PluginError("terminal.agentText must be UTF-8 text up to 256 KiB without NUL")
                terminal_id = terminal.get("terminalId", 0)
                if type(terminal_id) is not int or terminal_id < 0:
                    raise PluginError("terminal.terminalId must be a non-negative integer")
                agent_ids = terminal.get("agentTerminalIds")
                if agent_ids is not None and (not isinstance(agent_ids, list) or len(agent_ids) > 64
                                              or any(type(item) is not int or item <= 0 for item in agent_ids)):
                    raise PluginError("terminal.agentTerminalIds must be an array of at most 64 positive integers")
                for flag in ("submit", "focus", "chooseTarget", "startIfNeeded"):
                    if flag in terminal and type(terminal[flag]) is not bool:
                        raise PluginError(f"terminal.{flag} must be a boolean")
                if "bracketedPaste" in terminal and terminal["bracketedPaste"] is not None and type(terminal["bracketedPaste"]) is not bool:
                    raise PluginError("terminal.bracketedPaste must be a boolean")
                if terminal.get("targetMode", "") not in ("", "auto", "agent", "shell"):
                    raise PluginError("terminal.targetMode must be auto, agent or shell")
            if "statusBar" in result:
                sb = result["statusBar"]
                if "statusbar.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports plugin status bar items.")
                if not isinstance(sb, dict):
                    raise PluginError("statusBar must be an object")
                if "text" not in sb or not _valid_status_bar_text(sb["text"], 160):
                    raise PluginError("statusBar.text must be single-line UTF-8 up to 160 bytes without control characters")
                short_text = sb.get("shortText")
                if short_text is not None and not _valid_status_bar_text(short_text, 80):
                    raise PluginError("statusBar.shortText must be single-line UTF-8 up to 80 bytes without control characters")
                tooltip = sb.get("tooltip")
                if tooltip is not None and not _valid_status_bar_text(tooltip, 200):
                    raise PluginError("statusBar.tooltip must be single-line UTF-8 up to 200 bytes without control characters")
                tone = sb.get("tone", "")
                if not isinstance(tone, str) or tone not in STATUS_BAR_TONES:
                    raise PluginError("statusBar.tone must be normal, muted, accent, success, warning or danger")
                interval = sb.get("intervalSeconds")
                if interval is not None and (type(interval) is not int or not 1 <= interval <= 300):
                    raise PluginError("statusBar.intervalSeconds must be an integer between 1 and 300")
            if "inlineCompletion" in result:
                ic = result["inlineCompletion"]
                if "completion.inline.v1" not in self.capabilities:
                    raise PluginError("Update SunBook to a version that supports inline completion plugins.")
                if (result.get("edits") or result.get("preview") is not None or result.get("popover") is not None
                        or result.get("terminal") is not None or result.get("statusBar") is not None):
                    raise PluginError("inlineCompletion cannot be combined with edits, preview, popover, terminal or statusBar")
                if not isinstance(ic, dict) or not isinstance(ic.get("items"), list):
                    raise PluginError("inlineCompletion.items must be an array")
                if len(ic["items"]) > MAX_INLINE_COMPLETION_ITEMS:
                    raise PluginError(f"inlineCompletion.items allows at most {MAX_INLINE_COMPLETION_ITEMS} entries")
                for item in ic["items"]:
                    if not isinstance(item, dict) or "text" not in item or not _valid_inline_completion_text(item["text"]):
                        raise PluginError("inlineCompletion item text must be UTF-8 up to 8 KiB and 32 lines without control characters")
            return result
        raise PluginError("Unknown method", -32601)

    def run(self):
        while True:
            line = sys.stdin.buffer.readline(MAX_MESSAGE + 1)
            if not line:
                return
            if len(line) > MAX_MESSAGE:
                print("SunBook request exceeds 4 MiB", file=sys.stderr)
                return
            request = None
            try:
                request = json.loads(line)
                if (not isinstance(request, dict) or request.get("jsonrpc") != "2.0"
                        or type(request.get("id")) is not int
                        or not isinstance(request.get("params"), dict)):
                    raise PluginError("Invalid request", -32600)
                result = self.dispatch(request.get("method"), request["params"])
                response = {"jsonrpc": "2.0", "id": request["id"], "result": result}
            except Exception as exc:
                request_id = request.get("id") if isinstance(request, dict) else None
                response = {"jsonrpc": "2.0", "id": request_id,
                            "error": {"code": getattr(exc, "code", -32000),
                                      "message": str(exc).encode("utf-8", "replace")[:2000].decode("utf-8", "ignore")}}
            try:
                data = json.dumps(response, ensure_ascii=False, allow_nan=False).encode("utf-8") + b"\n"
            except (TypeError, ValueError, UnicodeError):
                data = (json.dumps({"jsonrpc": "2.0", "id": response["id"],
                                    "error": {"code": -32603, "message": "Command result is not valid JSON/UTF-8"}}) + "\n").encode()
            if len(data) > MAX_MESSAGE:
                data = (json.dumps({"jsonrpc": "2.0", "id": response["id"],
                                    "error": {"code": -32000, "message": "Result exceeds 4 MiB"}}) + "\n").encode()
            sys.stdout.buffer.write(data)
            sys.stdout.buffer.flush()
