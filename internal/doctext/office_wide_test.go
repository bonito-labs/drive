package doctext

import (
	"strings"
	"testing"
)

func TestWideSpreadsheetCellBoundaries(t *testing.T) {
	d, err := Text("inventory.xlsx", zipped(t,
		"xl/workbook.xml", `<workbook xmlns:r="r"><sheets><sheet name="Stock" sheetId="1" r:id="a"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels", `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml", `<worksheet><sheetData><row r="1">
			<c r="IW1" t="inlineStr"><is><t>North</t></is></c>
			<c r="IX1" t="inlineStr"><is><t>Depot</t></is></c>
			<c r="XFD1"><v>42</v></c>
		</row></sheetData></worksheet>`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if d.Text != strings.Repeat("\t", maxColumns)+"North\tDepot\t42\n" {
		t.Fatalf("got %d bytes ending in %q", len(d.Text), strings.TrimLeft(d.Text, "\t"))
	}
	if got := place(t, d, "Depot"); got != "Stock!IX1" {
		t.Errorf("Depot at %q, want Stock!IX1", got)
	}
}
