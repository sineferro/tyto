// SPDX-License-Identifier: BSD-3-Clause

// Package pldm encodes and decodes PLDM messages as a firmware device reads and writes them: the header, the base commands and
// those of firmware update in the layouts of its first version. A message here begins at the header, without the byte of the
// transport that says what it carries. Errors are fixed words that quote none of the bytes.
package pldm
