package mapping

import "github.com/jp2195/flowsvc/decode"

// ntpEpochOffset is the seconds from the NTP epoch (1900) to the Unix
// epoch (1970), for IPFIX's dateTimeMicroseconds and dateTimeNanoseconds.
const ntpEpochOffset = 2_208_988_800

// flowTimes returns a record's first- and last-packet times in Unix
// nanoseconds on the exporter's clock, or 0 for one it cannot place. Each
// end is resolved independently, from the first of these the record has:
//
//   - absolute: flowStart/EndNanoseconds, -Microseconds (both NTP format),
//     -Milliseconds, -Seconds
//   - relative to the export time: flowStart/EndDeltaMicroseconds
//   - relative to the exporter's boot: flowStart/EndSysUpTime, placed with
//     the datagram's uptime and export time (NetFlow v5 and v9), or with
//     systemInitTimeMilliseconds in the record (IPFIX)
//
// sFlow samples carry no times.
func flowTimes(p *decode.Packet, r *reader) (start, end uint64) {
	return flowTime(p, r, ieFlowStartNanos, ieFlowStartMicros, ieFlowStartMillis, ieFlowStartSeconds,
			ieFlowStartDeltaMicros, ieFlowStartSysUpTime),
		flowTime(p, r, ieFlowEndNanos, ieFlowEndMicros, ieFlowEndMillis, ieFlowEndSeconds,
			ieFlowEndDeltaMicros, ieFlowEndSysUpTime)
}

func flowTime(p *decode.Packet, r *reader, nanos, micros, millis, secs, delta, uptime uint16) uint64 {
	if v, ok := r.u64(nanos); ok {
		return ntpToUnixNanos(v)
	}
	if v, ok := r.u64(micros); ok {
		// dateTimeMicroseconds: the low 11 bits of the fraction are not
		// significant (RFC 7011, section 6.1.9).
		return ntpToUnixNanos(v &^ 0x7ff)
	}
	if v, ok := r.u64(millis); ok {
		return v * 1_000_000
	}
	if v, ok := r.u64(secs); ok {
		return v * 1_000_000_000
	}
	exportNs := uint64(p.ExportSecs)*1_000_000_000 + uint64(p.ExportNsecs)
	if v, ok := r.u64(delta); ok && p.ExportSecs != 0 {
		if d := v * 1000; d <= exportNs {
			return exportNs - d
		}
		return 0
	}
	if v, ok := r.u64(uptime); ok {
		if p.SysUptimeMs != 0 && p.ExportSecs != 0 {
			// The flow ended (uptime - v) ms before the datagram was sent.
			// Both are 32-bit millisecond counters that wrap every 49.7
			// days, and the subtraction in 32 bits stays right across a
			// wrap.
			ago := uint64(p.SysUptimeMs-uint32(v)) * 1_000_000
			if ago <= exportNs {
				return exportNs - ago
			}
			return 0
		}
		if boot, ok := r.u64(ieSystemInitTimeMillis); ok {
			return (boot + v) * 1_000_000
		}
	}
	return 0
}

// ntpToUnixNanos converts a 64-bit NTP timestamp (seconds since 1900 in the
// high 32 bits, a binary fraction in the low 32) to Unix nanoseconds. A time
// before 1970 has no Unix representation here and becomes 0.
func ntpToUnixNanos(v uint64) uint64 {
	secs := v >> 32
	if secs < ntpEpochOffset {
		return 0
	}
	frac := v & 0xffffffff
	return (secs-ntpEpochOffset)*1_000_000_000 + frac*1_000_000_000>>32
}
