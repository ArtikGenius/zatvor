package probe

// TimeZoneCountry returns the upper-case ISO 3166 country of the Windows
// time zone, or "" when it cannot be told or off Windows. It reads the zone
// on every call, so a change of zone shows at once (K29).
func TimeZoneCountry() string { return countryOfWindowsZone(windowsZoneKey()) }

func countryOfWindowsZone(key string) string { return windowsZoneCountry[key] }
