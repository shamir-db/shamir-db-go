package value

import "testing"

func TestExactDecimalAndRecordID(t *testing.T) {
	for _, text := range []string{"0", "1", "0.000000001", "999999999999.999999999", "-123.456", "79228162514264337593543950335"} {
		decimal, err := ParseDecimal(text)
		if err != nil {
			t.Fatalf("ParseDecimal(%q): %v", text, err)
		}
		if decimal != Decimal(text) {
			t.Fatalf("ParseDecimal(%q) = %q", text, decimal)
		}
	}
	decimal, err := ParseDecimal("-12345678901234567890.0000000000000000001e+4")
	if err != nil {
		t.Fatal(err)
	}
	if decimal != Decimal("-12345678901234567890.0000000000000000001e+4") {
		t.Fatalf("ParseDecimal exponent = %q", decimal)
	}
	for _, invalid := range []string{"", ".", "1e", "--2", "1_000"} {
		if _, err := ParseDecimal(invalid); err == nil {
			t.Errorf("ParseDecimal(%q) unexpectedly succeeded", invalid)
		}
	}
	var id RecordID
	for i := range id {
		id[i] = byte(i)
	}
	parsed, err := ParseRecordID(id.String())
	if err != nil || parsed != id {
		t.Fatalf("record id round trip = %v, %v", parsed, err)
	}
	if _, err := ParseRecordID("0OIl"); err == nil {
		t.Fatal("invalid base58 id unexpectedly succeeded")
	}
}

func TestNewRecordID(t *testing.T) {
	first, second := NewRecordID(), NewRecordID()
	if first == second || first == (RecordID{}) {
		t.Errorf("got %s and %s", first, second)
	}
	if again, err := ParseRecordID(first.String()); err != nil || again != first {
		t.Errorf("%s is read as %s, %v", first, again, err)
	}
}
