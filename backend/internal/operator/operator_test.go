package operator

import (
	"os"
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

func TestLoadFromEnv_Missing(t *testing.T) {
	os.Unsetenv("OPERATOR_SEED")
	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected error when OPERATOR_SEED is missing")
	}
}

func TestLoadFromEnv_Invalid(t *testing.T) {
	os.Setenv("OPERATOR_SEED", "not-a-seed")
	defer os.Unsetenv("OPERATOR_SEED")
	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected error for invalid seed")
	}
}

func TestLoadFromEnv_Valid(t *testing.T) {
	kp, _ := nkeys.CreateOperator()
	seed, _ := kp.Seed()
	os.Setenv("OPERATOR_SEED", string(seed))
	defer os.Unsetenv("OPERATOR_SEED")

	op, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := op.PublicKey(); len(got) == 0 || got[0] != 'O' {
		t.Fatalf("public key does not start with O: %q", got)
	}
}

func TestSignAccountClaims(t *testing.T) {
	kp, _ := nkeys.CreateOperator()
	seed, _ := kp.Seed()
	os.Setenv("OPERATOR_SEED", string(seed))
	defer os.Unsetenv("OPERATOR_SEED")

	op, _ := LoadFromEnv()

	akp, _ := nkeys.CreateAccount()
	apub, _ := akp.PublicKey()

	claims := NewAccountClaims(apub, "acme")
	tok, err := op.SignAccountClaims(claims)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if tok == "" {
		t.Fatal("empty token")
	}
}

func TestSignDeleteRequest(t *testing.T) {
	kp, _ := nkeys.CreateOperator()
	seed, _ := kp.Seed()
	os.Setenv("OPERATOR_SEED", string(seed))
	defer os.Unsetenv("OPERATOR_SEED")

	op, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("load operator: %v", err)
	}

	akp, _ := nkeys.CreateAccount()
	apub, _ := akp.PublicKey()

	tok, err := op.SignDeleteRequest(apub)
	if err != nil {
		t.Fatalf("sign delete request: %v", err)
	}

	claims, err := jwt.DecodeGeneric(tok)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	// NATS requires a self-signed claim from the operator.
	if claims.Subject != op.PublicKey() || claims.Issuer != op.PublicKey() {
		t.Fatalf("expected self-signed by operator, got subject=%q issuer=%q", claims.Subject, claims.Issuer)
	}
	accounts, ok := claims.Data["accounts"].([]any)
	if !ok || len(accounts) != 1 || accounts[0] != apub {
		t.Fatalf("expected accounts list [%s], got %+v", apub, claims.Data["accounts"])
	}
}

func TestSignDeleteRequest_MultipleAccounts(t *testing.T) {
	kp, _ := nkeys.CreateOperator()
	seed, _ := kp.Seed()
	os.Setenv("OPERATOR_SEED", string(seed))
	defer os.Unsetenv("OPERATOR_SEED")

	op, _ := LoadFromEnv()

	var pubs []string
	for range 2 {
		akp, _ := nkeys.CreateAccount()
		pub, _ := akp.PublicKey()
		pubs = append(pubs, pub)
	}

	tok, err := op.SignDeleteRequest(pubs...)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	claims, err := jwt.DecodeGeneric(tok)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	accounts, ok := claims.Data["accounts"].([]any)
	if !ok || len(accounts) != 2 {
		t.Fatalf("expected 2 accounts, got %+v", claims.Data["accounts"])
	}
}
