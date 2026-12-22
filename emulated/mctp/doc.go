// SPDX-License-Identifier: BSD-3-Clause

// Package mctp encodes and decodes MCTP over SMBus: the block write that carries one packet, the packets of a message, and the
// control messages an endpoint answers. It keeps no state but the packets of the messages it is putting together, under a
// bound. Errors are fixed words that quote none of the bytes.
package mctp
