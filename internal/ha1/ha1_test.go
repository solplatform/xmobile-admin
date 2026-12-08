package ha1

import "testing"

func TestDigestHA1AdminLab(t *testing.T) {
	got, err := DigestHA1("admin", "x.com", "admin", "MD5")
	if err != nil {
		t.Fatal(err)
	}
	const want = "ae7a4ec384cff917f0d177eebd9feebb"
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if !Verify("admin", "x.com", "admin", want, "MD5") {
		t.Fatal("verify failed")
	}
}
