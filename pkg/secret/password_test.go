package secret

import "testing"

func TestPasswordVerifier(t *testing.T) {
	a, err := HashPassword("test password")
	if err != nil {
		t.Fatal(err)
	}
	b, err := HashPassword("test password")
	if err != nil {
		t.Fatal(err)
	}
	if a == b || !VerifyPassword(a, "test password") || VerifyPassword(a, "wrong") || VerifyPassword("sha256", "test password") {
		t.Fatal("口令校验或独立盐异常")
	}
}
