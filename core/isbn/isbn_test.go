package isbn

import (
	"errors"
	"testing"
)

func TestValidate_ISBN10Valid(t *testing.T) {
	ok, err := Validate("0306406152")
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if !ok {
		t.Error("Validate() = false, want true")
	}
}

func TestValidate_ISBN10Hyphenated(t *testing.T) {
	ok, err := Validate("0-306-40615-2")
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if !ok {
		t.Error("Validate() = false, want true")
	}
}

func TestValidate_ISBN10InvalidChecksum(t *testing.T) {
	ok, err := Validate("0306406151")
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if ok {
		t.Error("Validate() = true, want false")
	}
}

func TestValidate_ISBN10XCheckDigit(t *testing.T) {
	// 0-9752298-0-X: a real ISBN-10 whose check digit is X (value 10).
	ok, err := Validate("097522980X")
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if !ok {
		t.Error("Validate() = false, want true")
	}
}

func TestValidate_ISBN13Valid(t *testing.T) {
	ok, err := Validate("9780306406157")
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if !ok {
		t.Error("Validate() = false, want true")
	}
}

func TestValidate_ISBN13InvalidChecksum(t *testing.T) {
	ok, err := Validate("9780306406158")
	if err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if ok {
		t.Error("Validate() = true, want false")
	}
}

func TestValidate_WrongLength(t *testing.T) {
	_, err := Validate("12345")
	if err == nil {
		t.Fatal("Validate() error = nil, want error for wrong length")
	}
}

func TestValidate_NonDigitCharacter(t *testing.T) {
	_, err := Validate("03064A6152")
	if err == nil {
		t.Fatal("Validate() error = nil, want error for non-digit character")
	}
}

func TestNormalize(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"978-0-306-40615-7", "9780306406157", false},
		{" 0 306 40615 2 ", "0306406152", false},
		{"097522980x", "097522980X", false},
		{"978\u20100\u2010306\u201040615\u20107", "9780306406157", false},
		{"9780306406158", "", true},
		{"12345", "", true},
		{"97803064061X7", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := Normalize(tt.in)
			if tt.wantErr {
				if err == nil || !errors.Is(err, ErrInvalid) {
					t.Fatalf("Normalize(%q) err = %v, want ErrInvalid", tt.in, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("Normalize(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestTo13(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"0306406152", "9780306406157", false},
		{"0-306-40615-2", "9780306406157", false},
		{"097522980X", "9780975229804", false},
		{"0765326353", "9780765326355", false},
		{"9780306406157", "9780306406157", false},
		{"979-10-90636-07-1", "9791090636071", false}, // 979 kept
		{"0306406151", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := To13(tt.in)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("To13(%q) = %q, %v; want %q (err %v)", tt.in, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestIs10(t *testing.T) {
	if !Is10("0-306-40615-2") || Is10("9780306406157") || Is10("0306406151") {
		t.Fatal("Is10 misclassified")
	}
}
