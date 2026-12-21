//! File sizes and times as the listing shows them.

const SIZE_SUFFIXES: [&str; 6] = ["B", "kB", "MB", "GB", "TB", "PB"];

/// A size in 1024-steps with two decimals ("1.50 kB"), or `-` for nothing (and for an empty
/// file). Rounds halves up, like JavaScript's `toFixed`, so 1152 bytes are "1.13 kB".
#[must_use]
pub fn size(bytes: Option<u64>) -> String {
    let Some(bytes) = bytes.filter(|&b| b > 0) else {
        return "-".to_owned();
    };
    let mut index = 0;
    let mut divisor: u128 = 1;
    while u128::from(bytes) >= divisor * 1024 && index < SIZE_SUFFIXES.len() - 1 {
        divisor *= 1024;
        index += 1;
    }
    // Exact: hundredths = round(bytes * 100 / divisor), ties up
    let scaled = u128::from(bytes) * 100;
    let mut hundredths = scaled / divisor;
    if (scaled % divisor) * 2 >= divisor {
        hundredths += 1;
    }
    format!(
        "{}.{:02} {}",
        hundredths / 100,
        hundredths % 100,
        SIZE_SUFFIXES[index]
    )
}

/// A time (milliseconds since the epoch) as UTC "YYYY-MM-DD HH:MM:SS.mmm", or `-`.
#[must_use]
pub fn date(millis: Option<i64>) -> String {
    let Some(millis) = millis else {
        return "-".to_owned();
    };
    let days = millis.div_euclid(86_400_000);
    let in_day = millis.rem_euclid(86_400_000);
    let (year, month, day) = civil_from_days(days);
    format!(
        "{year:04}-{month:02}-{day:02} {:02}:{:02}:{:02}.{:03}",
        in_day / 3_600_000,
        in_day / 60_000 % 60,
        in_day / 1000 % 60,
        in_day % 1000,
    )
}

/// Days since 1970-01-01 to a proleptic Gregorian date (Howard Hinnant's algorithm).
fn civil_from_days(days: i64) -> (i64, i64, i64) {
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    (year, month, day)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sizes() {
        assert_eq!(size(None), "-");
        assert_eq!(size(Some(0)), "-");
        assert_eq!(size(Some(1)), "1.00 B");
        assert_eq!(size(Some(1023)), "1023.00 B");
        assert_eq!(size(Some(1024)), "1.00 kB");
        assert_eq!(size(Some(1152)), "1.13 kB"); // 1.125: ties round up
        assert_eq!(size(Some(1_536)), "1.50 kB");
        assert_eq!(size(Some(1_048_576)), "1.00 MB");
        assert_eq!(size(Some(5_368_709_120)), "5.00 GB");
        assert_eq!(size(Some(1u64 << 50)), "1.00 PB");
        // Past PB it stays in PB
        assert_eq!(size(Some(1u64 << 60)), "1024.00 PB");
        assert_eq!(size(Some(u64::MAX)), "16384.00 PB");
    }

    #[test]
    fn dates() {
        assert_eq!(date(None), "-");
        assert_eq!(date(Some(0)), "1970-01-01 00:00:00.000");
        assert_eq!(date(Some(1_709_210_096_789)), "2024-02-29 12:34:56.789");
        assert_eq!(date(Some(951_782_400_000)), "2000-02-29 00:00:00.000");
        assert_eq!(date(Some(-1)), "1969-12-31 23:59:59.999");
        assert_eq!(date(Some(4_102_444_799_000)), "2099-12-31 23:59:59.000");
    }
}
