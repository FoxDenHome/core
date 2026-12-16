# NuttX PTP Daemon Port Example

This example component presents port of [Nuttx PTP Daemon](https://github.com/apache/nuttx-apps/tree/master/netutils/ptpd) for ESP-IDF.

## Upstream Information

| Field | Value |
| --- | --- |
| upstream | https://github.com/apache/nuttx-apps |
| imported app | netutils/ptpd |
| upstream commit | `54bef649ea14d293128545f24c9db2594197a327` |
| date imported | 4/2/2026 |

## tinytime changes

Vendored from ESP-IDF `v6.1.1` `examples/ethernet/ptp/components/ptpd` (Apache-2.0).
Search `ptpd.c` and `ptpv2.h` for `tinytime` to find each change:

1. Event and general messages go to `01:1B:19:00:00:00`. Upstream sends them to the
   link-local `01:80:C2:00:00:0E`, which ordinary switches do not forward.
2. `esp_eth_clock_init()` returning `ESP_ERR_INVALID_STATE` is accepted. tinytime
   initializes and disciplines the PTP clock itself before ptpd starts.
3. Announces carry `currentUtcOffset` (`CONFIG_TT_UTC_TAI_OFFSET`) and set the
   `ptpTimescale` and `currentUtcOffsetValid` flags, because the clock runs on TAI.
4. Optional 802.1Q tagging (`ptpd_config_s.vlan_tci`). With a tag, the L2 TAP socket
   filters on `0x8100`, and the application's receive path must pass it only PTP
   frames from the right VLAN.
5. `ptp_net_recv()` returns and copies only the PTP message. Upstream copied the
   frame length, header included, from after the header, overrunning the receive
   buffer on a full-size frame.
6. `ptpd_config_s.msg_hook`, if set, is called for every message sent and every
   message received in the domain, with the sender's port identity. tinytime counts
   messages and lists PTP clients and other grandmasters on `/status` with it.
