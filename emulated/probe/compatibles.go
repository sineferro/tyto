// SPDX-License-Identifier: BSD-3-Clause

package probe

// compatibles is data: the compatible strings of the controllers of lines the probe tells apart, as filepath.Match
// patterns, the first that matches deciding. A SoC's own GPIO controller, and the layout of its registers, is known
// only by the name its binding gives it, which carries its maker's name; held here, those names stay out of the code
// that reads a tree. A SoC of another family is a row here.
var compatibles = []compatible{
	{pattern: "aspeed,*-sgpiom", kind: KindSerial},
	{pattern: "aspeed,ast2400-gpio", kind: KindGPIO, soc: true, banked: true, lpc: 0x1e789000},
	{pattern: "aspeed,ast2500-gpio", kind: KindGPIO, soc: true, banked: true, lpc: 0x1e789000},
	{pattern: "aspeed,ast2600-gpio", kind: KindGPIO, soc: true, banked: true, lpc: 0x1e789000},
	{pattern: "aspeed,*-gpio", kind: KindGPIO, soc: true},
	{pattern: "*,pca95*", kind: KindExpander},
	{pattern: "*,pca96*", kind: KindExpander},
	{pattern: "*,tca95*", kind: KindExpander},
}

type compatible struct {
	pattern string
	kind    string
	soc     bool   // the SoC's own, whose unit address picks the main one among them
	banked  bool   // its registers are laid out in banks of 32 lines, as watched reads them
	lpc     uint32 // where the SoC has the registers of its LPC block, as hostPorts reads them; 0 where it is not known
}
