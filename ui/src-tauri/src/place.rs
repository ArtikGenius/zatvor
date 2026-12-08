//! Where the popup goes: next to the tray icon, inside the work area of the
//! monitor that holds the icon. Moved from the stage 0c prototype
//! (proto/ui/tauri), where the Retina bug was found and fixed.

use tauri::{Manager, PhysicalPosition, Rect, WebviewWindow};

/// The popup's size in logical pixels (spec: 360×560).
pub const W: f64 = 360.0;
pub const H: f64 = 560.0;
const GAP: f64 = 8.0;

/// Puts the popup next to the tray icon (see popup_position); without a tray
/// rect, at the top right of the primary monitor.
pub fn place(w: &WebviewWindow, rect: Option<Rect>) {
    let tray = rect.or_else(|| w.app_handle().tray_by_id(crate::tray::ID).and_then(|t| t.rect().ok().flatten()));
    let scale = w.scale_factor().unwrap_or(1.0);
    let tray = tray.map(|t| {
        let p: PhysicalPosition<f64> = t.position.to_physical(scale);
        let s: tauri::PhysicalSize<f64> = t.size.to_physical(scale);
        (p.x, p.y, s.width, s.height)
    });
    let mons: Vec<Mon> = w
        .available_monitors()
        .unwrap_or_default()
        .iter()
        .map(|m| Mon {
            x: m.position().x as f64,
            y: m.position().y as f64,
            w: m.size().width as f64,
            h: m.size().height as f64,
            wx: m.work_area().position.x as f64,
            wy: m.work_area().position.y as f64,
            ww: m.work_area().size.width as f64,
            wh: m.work_area().size.height as f64,
            scale: m.scale_factor(),
        })
        .collect();
    let primary = w
        .primary_monitor()
        .ok()
        .flatten()
        .and_then(|p| mons.iter().position(|m| m.x == p.position().x as f64 && m.y == p.position().y as f64));
    if let Some((x, y)) = popup_position(tray, &mons, primary.unwrap_or(0)) {
        let _ = w.set_position(PhysicalPosition::new(x, y));
    }
}

/// The panel's preferred and least size in logical pixels.
pub const PANEL_W: f64 = 1040.0;
pub const PANEL_H: f64 = 720.0;
pub const PANEL_MIN_W: f64 = 720.0;
pub const PANEL_MIN_H: f64 = 480.0;

/// The panel's opening size for a work area of ww×wh logical pixels: the
/// preferred size, shrunk to 92% of the work area on a small or scaled
/// screen (a 1080p screen at 150% has 1280×~690), never below the least size
/// unless the work area itself is smaller.
pub fn panel_size(ww: f64, wh: f64) -> (f64, f64) {
    let fit = |pref: f64, least: f64, work: f64| {
        if work.is_nan() || work <= 0.0 {
            return pref;
        }
        pref.min((work * 0.92).floor()).max(least.min(work))
    };
    (fit(PANEL_W, PANEL_MIN_W, ww), fit(PANEL_H, PANEL_MIN_H, wh))
}

/// Sizes the panel to its monitor's work area (panel_size) and centres it.
pub fn fit_panel(w: &WebviewWindow) {
    let mon = w.current_monitor().ok().flatten().or_else(|| w.primary_monitor().ok().flatten());
    let Some(m) = mon else { return };
    let scale = m.scale_factor();
    let (pw, ph) = panel_size(m.work_area().size.width as f64 / scale, m.work_area().size.height as f64 / scale);
    let _ = w.set_size(tauri::LogicalSize::new(pw, ph));
    // Centre in the work area, not the whole monitor: the taskbar stays clear.
    let wa = m.work_area();
    let x = wa.position.x as f64 + (wa.size.width as f64 - pw * scale) / 2.0;
    let y = wa.position.y as f64 + (wa.size.height as f64 - ph * scale) / 2.0;
    let _ =
        w.set_position(PhysicalPosition::new(x.max(wa.position.x as f64) as i32, y.max(wa.position.y as f64) as i32));
}

/// A monitor in physical pixels: full bounds, work area, scale factor.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct Mon {
    pub x: f64,
    pub y: f64,
    pub w: f64,
    pub h: f64,
    pub wx: f64,
    pub wy: f64,
    pub ww: f64,
    pub wh: f64,
    pub scale: f64,
}

/// Top-left corner (physical pixels) for the popup next to a tray icon given
/// as (x, y, width, height) in physical pixels: above it for a bottom taskbar,
/// below it for a top bar (macOS menu bar), beside it for a left/right
/// taskbar; clamped to the work area. The monitor is the one whose physical
/// bounds hold the icon's centre (all values in one coordinate space, so a
/// Retina screen works: Tauri's monitor_from_point expects points on macOS).
pub fn popup_position(tray: Option<(f64, f64, f64, f64)>, mons: &[Mon], primary: usize) -> Option<(i32, i32)> {
    let inside = |m: &Mon, x: f64, y: f64| x >= m.x && x < m.x + m.w && y >= m.y && y < m.y + m.h;
    let Some((tx, ty, tw, th)) = tray else {
        let m = mons.get(primary).or(mons.first())?;
        let (pw, gap) = (W * m.scale, GAP * m.scale);
        return Some(((m.wx + m.ww - pw - gap).round() as i32, (m.wy + gap).round() as i32));
    };
    let (cx, cy) = (tx + tw / 2.0, ty + th / 2.0);
    let m = mons.iter().find(|m| inside(m, cx, cy))?;
    let (pw, ph, gap) = (W * m.scale, H * m.scale, GAP * m.scale);
    let (ax, ay, aw, ah) = (m.wx, m.wy, m.ww, m.wh);
    let (mut x, mut y);
    if cy >= ay + ah {
        // bottom taskbar
        x = cx - pw / 2.0;
        y = ay + ah - ph - gap;
    } else if ty + th <= ay {
        // top bar
        x = cx - pw / 2.0;
        y = ay + gap;
    } else if cx <= ax {
        x = ax + gap;
        y = cy - ph / 2.0;
    } else if cx >= ax + aw {
        x = ax + aw - pw - gap;
        y = cy - ph / 2.0;
    } else {
        // tray inside the work area (auto-hide taskbar): above or below it
        x = cx - pw / 2.0;
        y = if cy > ay + ah / 2.0 { ty - ph - gap } else { ty + th + gap };
    }
    // max/min instead of clamp: clamp panics when the area is smaller than the popup
    x = x.min(ax + aw - pw - gap).max(ax + gap);
    y = y.min(ay + ah - ph).max(ay);
    Some((x.round() as i32, y.round() as i32))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn panel_fits_a_scaled_1080p_screen() {
        // 1920×1080 at 150% with a bottom taskbar: 1280×688 logical.
        let (w, h) = panel_size(1280.0, 688.0);
        assert_eq!((w, h), (1040.0, 632.0));
    }

    #[test]
    fn panel_keeps_its_size_on_a_big_screen() {
        assert_eq!(panel_size(2560.0, 1400.0), (PANEL_W, PANEL_H));
    }

    #[test]
    fn panel_never_below_least_size_nor_above_the_screen() {
        assert_eq!(panel_size(800.0, 500.0), (736.0, PANEL_MIN_H));
        assert_eq!(panel_size(760.0, 500.0), (PANEL_MIN_W, PANEL_MIN_H));
        assert_eq!(panel_size(600.0, 400.0), (600.0, 400.0));
        assert_eq!(panel_size(0.0, 0.0), (PANEL_W, PANEL_H));
    }

    // MacBook Pro 14" Retina: 1512x982 points at scale 2, menu bar 37 points.
    fn retina() -> Mon {
        Mon { x: 0.0, y: 0.0, w: 3024.0, h: 1964.0, wx: 0.0, wy: 74.0, ww: 3024.0, wh: 1890.0, scale: 2.0 }
    }

    #[test]
    fn retina_menu_bar_icon_right_half() {
        // icon at x=1300 points: physical 2600, outside 1512 points (the old bug)
        let p = popup_position(Some((2600.0, 0.0, 64.0, 74.0)), &[retina()], 0).unwrap();
        assert_eq!(p, (2632 - 360, 74 + 16));
    }

    #[test]
    fn retina_icon_near_right_edge_is_clamped() {
        let p = popup_position(Some((2980.0, 0.0, 40.0, 74.0)), &[retina()], 0).unwrap();
        assert_eq!(p.0, 3024 - 720 - 16);
    }

    #[test]
    fn windows_bottom_taskbar() {
        let m = Mon { x: 0.0, y: 0.0, w: 1920.0, h: 1080.0, wx: 0.0, wy: 0.0, ww: 1920.0, wh: 1032.0, scale: 1.0 };
        let p = popup_position(Some((1700.0, 1040.0, 24.0, 32.0)), &[m], 0).unwrap();
        assert_eq!(p, (1712 - 180, 1032 - 560 - 8));
    }

    #[test]
    fn no_tray_rect_uses_top_right_of_primary() {
        assert_eq!(popup_position(None, &[retina()], 0), Some((3024 - 720 - 16, 74 + 16)));
    }

    #[test]
    fn tiny_work_area_does_not_panic() {
        let m = Mon { x: 0.0, y: 0.0, w: 300.0, h: 300.0, wx: 0.0, wy: 0.0, ww: 300.0, wh: 300.0, scale: 1.0 };
        assert!(popup_position(Some((100.0, 290.0, 10.0, 10.0)), &[m], 0).is_some());
    }

    #[test]
    fn icon_off_every_monitor() {
        assert_eq!(popup_position(Some((9000.0, 0.0, 10.0, 10.0)), &[retina()], 0), None);
    }
}
