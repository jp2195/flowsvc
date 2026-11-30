// Package decode turns NetFlow v5, NetFlow v9, IPFIX and sFlow v5 datagrams
// into one neutral shape: records made of IPFIX information elements, each an
// (enterprise number, element ID, raw value) triple.
//
// It is the only package in this module that imports GoFlow2, and no GoFlow2
// type appears in its API (TestNoGoFlow2InAPI and TestOnlyDecodeImportsGoFlow2
// hold both). Swapping or patching the decoders behind it changes nothing
// for its callers.
//
// What each protocol contributes:
//
//   - NetFlow v9 and IPFIX: the fields exactly as the exporter's template
//     describes them, decoded by GoFlow2. Element IDs are the exporter's.
//     For IPFIX an enterprise-specific element has its enterprise bit
//     cleared and the number in Enterprise.
//   - NetFlow v5: GoFlow2 decodes the fixed record; this package expresses
//     each field as the IPFIX element with the same meaning (see the IE*
//     constants), so a v5 record and an IPFIX record map the same way.
//   - sFlow v5: GoFlow2 decodes the datagram and its flow samples. The
//     sampled packet header it returns as raw bytes is parsed here, from
//     Ethernet down to the transport ports, and expressed as IPFIX elements
//     too.
//
// A Decoder is not safe for concurrent use: the collector gives each socket
// goroutine its own. Templates are shared by every Decoder in the process,
// keyed by exporter address, observation domain and template ID, so which
// socket a datagram arrives on does not matter.
//
// Everything a Decode call returns -- records, field values -- refers to
// memory the Decoder reuses. It is valid until the next Decode call on the
// same Decoder.
package decode
