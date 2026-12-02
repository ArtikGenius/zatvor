//! The tray icon: a ring in the state colour around a dark disc with up to two
//! upper-case letters of the exit country, drawn from a built-in 5×7 pixel
//! font. Pure integer arithmetic, so the pixels are the same on every OS.

/// Where the connection is, as the tray shows it.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Phase {
    Disconnected,
    Connecting,
    Connected,
    /// The tunnel broke after a connect (the API's "degraded").
    Degraded,
    /// Connect did not finish (the API's "failed").
    Error,
}

impl Phase {
    /// The phase of the API's `State.phase`; anything unknown is Disconnected.
    pub fn from_api(s: &str) -> Phase {
        match s {
            "connecting" => Phase::Connecting,
            "connected" => Phase::Connected,
            "degraded" => Phase::Degraded,
            "failed" => Phase::Error,
            _ => Phase::Disconnected,
        }
    }

    /// The ring colour: the ok / warn / bad / muted tokens (dark set, which
    /// reads on both light and dark taskbars).
    fn colour(self) -> [u8; 3] {
        match self {
            Phase::Connected => OK,
            Phase::Connecting | Phase::Degraded => WARN,
            Phase::Error => BAD,
            Phase::Disconnected => MUTED,
        }
    }
}

const OK: [u8; 3] = [0x5E, 0xDC, 0x9F];
const WARN: [u8; 3] = [0xF4, 0xB7, 0x40];
const BAD: [u8; 3] = [0xFF, 0x8A, 0x7A];
const MUTED: [u8; 3] = [0x95, 0xA5, 0xBB];
/// The disc behind the letters (background token) and the letters (text token).
const DISC: [u8; 3] = [0x12, 0x1B, 0x28];
const TEXT: [u8; 3] = [0xE7, 0xEE, 0xF7];

/// Side of the icon at scale 1, in pixels.
pub const BASE: u32 = 16;

/// A square RGBA image (straight alpha), row by row.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Rgba {
    pub size: u32,
    pub data: Vec<u8>,
}

/// Draws the icon for state and country (up to its first two ASCII letters,
/// upper-cased) at BASE × scale pixels (scale ≥ 1).
pub fn render(state: Phase, country: &str, scale: u32) -> Rgba {
    let s = scale.max(1);
    let size = BASE * s;
    let mut data = vec![0u8; (size * size * 4) as usize];
    // Distances in 1/8 pixel: 4×4 samples per pixel at odd eighths.
    let c = (BASE * 4 * s) as i64; // centre: 8 px
    let outer = (BASE * 4 * s) as i64; // radius 8 px
    let inner = (54 * s) as i64; // radius 6.75 px
    let ring = state.colour();
    for y in 0..size {
        for x in 0..size {
            let (mut n_ring, mut n_disc) = (0u32, 0u32);
            for sy in 0..4 {
                for sx in 0..4 {
                    let dx = (8 * x + 2 * sx + 1) as i64 - c;
                    let dy = (8 * y + 2 * sy + 1) as i64 - c;
                    let d = dx * dx + dy * dy;
                    if d < inner * inner {
                        n_disc += 1;
                    } else if d < outer * outer {
                        n_ring += 1;
                    }
                }
            }
            let n = n_ring + n_disc;
            if n == 0 {
                continue;
            }
            let i = ((y * size + x) * 4) as usize;
            for k in 0..3 {
                let sum = ring[k] as u32 * n_ring + DISC[k] as u32 * n_disc;
                data[i + k] = ((sum + n / 2) / n) as u8;
            }
            data[i + 3] = ((n * 255 + 8) / 16) as u8;
        }
    }
    let letters: Vec<u8> =
        country.bytes().filter(u8::is_ascii_alphabetic).map(|b| b.to_ascii_uppercase()).take(2).collect();
    if !letters.is_empty() {
        let width = 6 * letters.len() as u32 - 1; // 5 columns each, 1 between
        let x0 = (size - width * s) / 2;
        let y0 = (size - 7 * s) / 2;
        for (n, l) in letters.iter().enumerate() {
            let glyph = FONT[(l - b'A') as usize];
            for (row, bits) in glyph.iter().enumerate() {
                for col in 0..5u32 {
                    if bits & (0x10 >> col) == 0 {
                        continue;
                    }
                    let px = x0 + (6 * n as u32 + col) * s;
                    let py = y0 + row as u32 * s;
                    for yy in py..py + s {
                        for xx in px..px + s {
                            let i = ((yy * size + xx) * 4) as usize;
                            data[i..i + 3].copy_from_slice(&TEXT);
                            data[i + 3] = 255;
                        }
                    }
                }
            }
        }
    }
    Rgba { size, data }
}

/// A–Z, 5×7: one byte per row, bit 4 is the left column.
const FONT: [[u8; 7]; 26] = [
    [0b01110, 0b10001, 0b10001, 0b11111, 0b10001, 0b10001, 0b10001], // A
    [0b11110, 0b10001, 0b10001, 0b11110, 0b10001, 0b10001, 0b11110], // B
    [0b01110, 0b10001, 0b10000, 0b10000, 0b10000, 0b10001, 0b01110], // C
    [0b11100, 0b10010, 0b10001, 0b10001, 0b10001, 0b10010, 0b11100], // D
    [0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b11111], // E
    [0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b10000], // F
    [0b01110, 0b10001, 0b10000, 0b10111, 0b10001, 0b10001, 0b01111], // G
    [0b10001, 0b10001, 0b10001, 0b11111, 0b10001, 0b10001, 0b10001], // H
    [0b01110, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110], // I
    [0b00111, 0b00010, 0b00010, 0b00010, 0b00010, 0b10010, 0b01100], // J
    [0b10001, 0b10010, 0b10100, 0b11000, 0b10100, 0b10010, 0b10001], // K
    [0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b11111], // L
    [0b10001, 0b11011, 0b10101, 0b10101, 0b10001, 0b10001, 0b10001], // M
    [0b10001, 0b10001, 0b11001, 0b10101, 0b10011, 0b10001, 0b10001], // N
    [0b01110, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01110], // O
    [0b11110, 0b10001, 0b10001, 0b11110, 0b10000, 0b10000, 0b10000], // P
    [0b01110, 0b10001, 0b10001, 0b10001, 0b10101, 0b10010, 0b01101], // Q
    [0b11110, 0b10001, 0b10001, 0b11110, 0b10100, 0b10010, 0b10001], // R
    [0b01111, 0b10000, 0b10000, 0b01110, 0b00001, 0b00001, 0b11110], // S
    [0b11111, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100], // T
    [0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01110], // U
    [0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01010, 0b00100], // V
    [0b10001, 0b10001, 0b10001, 0b10101, 0b10101, 0b10101, 0b01010], // W
    [0b10001, 0b10001, 0b01010, 0b00100, 0b01010, 0b10001, 0b10001], // X
    [0b10001, 0b10001, 0b01010, 0b00100, 0b00100, 0b00100, 0b00100], // Y
    [0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b10000, 0b11111], // Z
];

#[cfg(test)]
mod tests {
    use super::*;

    /// FNV-1a 64 of the size and the pixels.
    fn hash(img: &Rgba) -> u64 {
        let mut h: u64 = 0xcbf29ce484222325;
        for b in img.size.to_le_bytes().iter().chain(img.data.iter()) {
            h ^= *b as u64;
            h = h.wrapping_mul(0x100000001b3);
        }
        h
    }

    fn pixel(img: &Rgba, x: u32, y: u32) -> [u8; 4] {
        let i = ((y * img.size + x) * 4) as usize;
        img.data[i..i + 4].try_into().unwrap()
    }

    #[test]
    fn icon_render() {
        let golden: [(Phase, &str, u32, u64); 6] = [
            (Phase::Connected, "NL", 1, 0x83f06721ea023260),
            (Phase::Connected, "NL", 2, 0xf24632d88de5e5b5),
            (Phase::Connecting, "", 1, 0x6c581b377e9d65d5),
            (Phase::Connecting, "", 2, 0x687c429c7a9ecd5d),
            (Phase::Error, "RU", 1, 0x7c4d2e6dd53def52),
            (Phase::Error, "RU", 2, 0xb386e57cbe3b742d),
        ];
        for (phase, country, scale, want) in golden {
            let img = render(phase, country, scale);
            assert_eq!(img.size, BASE * scale);
            assert_eq!(img.data.len(), (img.size * img.size * 4) as usize);
            assert_eq!(hash(&img), want, "{phase:?} {country:?} scale {scale}: {:#018x}", hash(&img));
        }
    }

    #[test]
    fn ring_has_the_state_colour_and_letters_the_text_colour() {
        for scale in [1, 2] {
            let img = render(Phase::Error, "ru", scale);
            let top = pixel(&img, img.size / 2, scale / 2); // the ring's top edge
            assert_eq!(&top[..3], &BAD, "scale {scale}");
            assert!(img.data.chunks(4).any(|p| p == [TEXT[0], TEXT[1], TEXT[2], 255]));
            assert_eq!(pixel(&img, 0, 0), [0, 0, 0, 0], "corners stay transparent");
        }
        let empty = render(Phase::Connecting, "", 1);
        assert!(!empty.data.chunks(4).any(|p| p[..3] == TEXT), "no letters for no country");
        assert_eq!(&pixel(&empty, 8, 0)[..3], &WARN);
        assert_eq!(render(Phase::Connected, "nl1", 1), render(Phase::Connected, "NL", 1));
    }

    #[test]
    fn phase_from_api() {
        assert_eq!(Phase::from_api("connected"), Phase::Connected);
        assert_eq!(Phase::from_api("connecting"), Phase::Connecting);
        assert_eq!(Phase::from_api("degraded"), Phase::Degraded);
        assert_eq!(Phase::from_api("failed"), Phase::Error);
        assert_eq!(Phase::from_api("disconnected"), Phase::Disconnected);
        assert_eq!(Phase::from_api("?"), Phase::Disconnected);
    }
}
