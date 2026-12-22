# Derived events

`flow-events` watches the flows ClickHouse holds and publishes what changes
as events, for other systems to act on. flowsvc decides nothing
about them: an alerting engine, a ticketing bridge or a dashboard consumes
them and decides what to do.

This page is the contract, along with
[`events/schema/events.v1.json`](../events/schema/events.v1.json), the JSON
Schema every event is valid against (the `events` package's tests hold every
event it makes to it). Raw flows have a contract of their own: protobuf
`FlowBatch` on the `FLOWS` stream (`proto/flow/v1`), too many to be
CloudEvents.

## Transport

| | |
|---|---|
| Stream | `FLOW_EVENTS`, file storage, limits retention, 7 days (`flowctl streams apply -events-max-age`) |
| Subjects | `events.flow.v1.<type>`: one per type, below |
| Body | a CloudEvents 1.0 event in structured JSON mode |
| Headers | `Content-Type: application/cloudevents+json`; `Nats-Msg-Id`: the event's `id` |
| Duplicates | JetStream drops a second publish of an id within 30 minutes |

Consume with a durable consumer of your own on `FLOW_EVENTS`, filtered to
the subjects you want, as consumers of raw flows do on `FLOWS`:

```
nats consumer add FLOW_EVENTS my-alerts --filter 'events.flow.v1.exporter_*' \
  --deliver all --ack explicit --pull
```

or follow live with `nats sub 'events.flow.v1.*'`.

**Delivery is at least once.** A consumer may see an event twice (a
redelivery, or a publish that outlived the duplicate window), and should
treat a repeated `id` as the same event. Events of one subject are stored
in the order they were found; across subjects there is no order.

## Envelope

Every event carries the same CloudEvents attributes:

| Attribute | Value |
|---|---|
| `specversion` | `"1.0"` |
| `id` | 32 hex digits derived from what the event reports (its source, type, subject and what identifies the detection), never from when it was found or which process found it. Two `flow-events` replicas, or one retrying, give a detection the same id |
| `source` | the deployment, `flow-events`' `source` setting: `/flowsvc` unless set. Set one per deployment where several publish to one consumer |
| `type` | `flow.v1.<type>`: the subject without its `events.` root |
| `subject` | what the event is about, by type, below |
| `time` | when what it reports happened, UTC: for an exporter event the time up to which flows had been stored when it was found, for a window event the window's end |
| `datacontenttype` | `"application/json"` |
| `data` | the type's payload, below |

A consumer must ignore attributes and data fields it does not know (see
[Versioning](#versioning)).

## Types

### `exporter_silent`

An exporter that sent flows within the last 24 hours (`seen_within`) has sent
none for 10 minutes (`after`). Published once per silence; `exporter_resumed`
ends it. Silence is counted from the end of the minute the last flow
arrived in, so an exporter is never called silent early. Subject: the
exporter's address.

Silence is judged on flows received, not on flows stored: while `flow-writer`
is stopped or behind, no exporter turns silent. An exporter whose
`flow-collector` is down does turn silent, since nothing it sends arrives.
An exporter that reports a flow only when it ends, or every active timeout,
can be quiet for that long with traffic flowing: keep `after` longer than the
longest active timeout your exporters use.

```json
{
  "specversion": "1.0",
  "id": "1f0a0cb7e1b2493c9a4f1a5be3a5f2d0",
  "source": "/flowsvc",
  "type": "flow.v1.exporter_silent",
  "subject": "192.0.2.1",
  "time": "2026-12-21T15:11:00Z",
  "datacontenttype": "application/json",
  "data": {
    "exporter": "192.0.2.1",
    "name": "edge1-ams1",
    "site": "ams1",
    "last_seen": "2026-12-21T15:00:00Z",
    "silent_after_seconds": 600
  }
}
```

| Field | |
|---|---|
| `exporter` | its address; IPv4 is never IPv4-mapped |
| `name`, `site` | reference data's, `""` when it has none |
| `last_seen` | the start of the minute its last flow arrived in |
| `silent_after_seconds` | the silence that made it silent |

### `exporter_resumed`

An exporter that `exporter_silent` reported sends flows again. Subject: the
exporter's address.

| Field | |
|---|---|
| `exporter`, `name`, `site` | as for `exporter_silent` |
| `silent_since` | the silent event's `last_seen` |
| `last_seen` | its newest flow now |
| `silent_seconds` | `last_seen` less `silent_since`, whole seconds |

Which exporters are silent outlives a restart: `flow-events` reads back the
exporter events `FLOW_EVENTS` holds when it starts. An exporter silent for
longer than the stream keeps events, through a restart, is reported silent
again.

### `top_talker_shift`

An AS entered or left the top 10 (`limit`) of a ranking by bits per second:
source ASes, or destination ASes, over a 15-minute window against the 15
minutes before it. AS 0, no AS known, is never ranked; a window with no
traffic to rank is no shift. Subject: the ranking's dimension, `src_as` or
`dst_as`.

```json
{
  "specversion": "1.0",
  "id": "b953af38325235d1c0bdc9c6b4fbe2ae",
  "source": "/flowsvc",
  "type": "flow.v1.top_talker_shift",
  "subject": "dst_as",
  "time": "2026-12-21T14:45:00Z",
  "datacontenttype": "application/json",
  "data": {
    "dimension": "dst_as",
    "limit": 10,
    "window": {"from": "2026-12-21T14:30:00Z", "to": "2026-12-21T14:45:00Z"},
    "previous_window": {"from": "2026-12-21T14:15:00Z", "to": "2026-12-21T14:30:00Z"},
    "entered": [{"as": 64500, "rank": 10, "bps": 20257251308.4}],
    "left": [{"as": 64499, "rank": 10, "bps": 20178021976.9}],
    "top": [{"as": 64503, "rank": 1, "bps": 21820046295.1}],
    "previous_top": [{"as": 64503, "rank": 1, "bps": 21790172113.8}]
  }
}
```

(`top` and `previous_top` are cut to their first entry here; an event
carries all ten.)

| Field | |
|---|---|
| `dimension` | `src_as` or `dst_as` |
| `limit` | how many make the top |
| `window`, `previous_window` | the two windows, `[from, to)` |
| `entered` | in `top` and not in `previous_top`, with their rank and rate now |
| `left` | in `previous_top` and not in `top`, with their rank and rate then |
| `top`, `previous_top` | both rankings whole, rank 1 first |

One of `entered` and `left` may be empty, never both. Two ASes that trade
places around the last rank make an event each time they do; the ranks and
rates say how close they were.

### `site_traffic_change`

Bits per second from one site to another over a 15-minute window moved by
half or more (`min_change`) against the same 15 minutes a week earlier
(`baseline`), with one of the two at least 10 Mb/s (`min_bps`). Only pairs
of known sites count: an address no prefix in reference data places is no
site. Said when a pair's traffic starts to differ, and again if it turns from
up to down or back: not for each further window it stays that way. A pair
back within `min_change` is not reported, and one that leaves it again is. A
baseline window with no traffic between sites at all (the
deployment is younger than the baseline, or sites were loaded since) is no
baseline, and nothing is said. Subject: `<src_site>-><dst_site>`.

| Field | |
|---|---|
| `src_site`, `dst_site` | the pair |
| `window`, `baseline_window` | the two windows, `[from, to)` |
| `bps`, `baseline_bps` | bits per second over each |
| `change` | `(bps - baseline_bps) / baseline_bps`: `0.5` up by half, `-1` gone. `null` when `baseline_bps` is 0: a pair new since the baseline |

## Windows

`top_talker_shift` and `site_traffic_change` judge fixed windows: each
starts at a whole multiple of its length (15 minutes: :00, :15, :30, :45,
UTC) and is judged once, `settle` (2 minutes) after it ends. A flow counts in
the window its `flow-collector` received it in. Each replica judges the same
windows, and an event's id comes from its window, so replicas never disagree
on one.

A window waits until every flow of it is stored, however long `flow-writer`
takes. Windows that came due while nothing could judge them (ClickHouse or
`flow-writer` stopped, `flow-events` itself down) are judged afterwards,
oldest first, up to 24 hours back; an event's `time` says which window it is
about. After a restart, `flow-events` goes on from the newest window
`FLOW_EVENTS` holds an event for. When it holds none, it starts at the newest
window.

## Settings

`flow-events -config events.yaml`; every key is optional.

| Key | Default | |
|---|---|---|
| `source` | `/flowsvc` | every event's CloudEvents `source` |
| `exporter_silence.after` | `10m` | the silence that makes an exporter silent, at least `1m` |
| `exporter_silence.seen_within` | `24h` | how recently an exporter must have sent flows to be watched, at most `168h` |
| `exporter_silence.every` | `1m` | how often exporters are checked |
| `top_talkers.window` | `15m` | window length, whole minutes |
| `top_talkers.settle` | `2m` | how long after a window ends it is judged |
| `top_talkers.limit` | `10` | how many make the top, at most 100 |
| `site_traffic.window`, `.settle` | `15m`, `2m` | as for top talkers |
| `site_traffic.baseline` | `168h` | how far back the window compared with lies, a whole number of windows |
| `site_traffic.min_change` | `0.5` | the smallest change reported, as a fraction of the baseline |
| `site_traffic.min_bps` | `10000000` | the rate one of the two windows must reach |

## Running it

`flow-events` reads as a user holding `flow_read` and writes no table. It
needs `FLOW_EVENTS`, and `flow-writer`'s consumer on `FLOWS`, which tells it
how far flows are stored (`flowctl streams apply`), and refuses a database whose
`schema_version` it does not expect. One replica is enough; a second
publishes nothing twice. A check that fails is tried again 30 seconds
later, and an event that could not be published is found and published on
the next check.

Its metrics, on `metrics_listen` (`:9484`):

| Series | |
|---|---|
| `flowsvc_events_published_total{type}` | events stored |
| `flowsvc_events_duplicates_total{type}` | events the stream already held |
| `flowsvc_events_publish_errors_total{type}` | publishes that failed |
| `flowsvc_events_check_errors_total{detector}` | checks that failed |
| `flowsvc_events_last_check_success_timestamp_seconds{detector}` | when each detector last checked cleanly; alert when it falls behind |
| `flowsvc_events_flows_stored_until_timestamp_seconds` | every flow received before this is in ClickHouse, and nothing after it is judged; alert when it falls behind: no event comes until it catches up |
| `flowsvc_events_check_duration_seconds{detector}` | how long each check took |

## Versioning

`v1` is in every subject and type. Within it, changes are additive only: a
new type on a new subject, a new data field, a new extension attribute.
A consumer ignores what it does not know. A change a consumer could trip on
(a field removed, renamed or given another meaning) is a new version on
`events.flow.v2.*`, published alongside v1 until consumers have moved.
