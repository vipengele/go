package httpclient

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

func TestAttributesFromWithoutWithAttributesIsNil(t *testing.T) {
	if a := AttributesFrom(context.Background()); a != nil {
		t.Errorf("AttributesFrom = %v, want nil", a)
	}
}

func TestWithAttributesInstallsOnceAndShares(t *testing.T) {
	ctx := WithAttributes(context.Background())

	a := AttributesFrom(ctx)
	if a == nil {
		t.Fatal("AttributesFrom returned nil after WithAttributes")
	}

	if again := WithAttributes(ctx); AttributesFrom(again) != a {
		t.Error("WithAttributes replaced the Attributes a context already carried")
	}

	child := context.WithValue(ctx, attemptKey{}, 2)
	if AttributesFrom(child) != a {
		t.Error("a derived context does not share the Attributes")
	}
}

func TestKeySetGet(t *testing.T) {
	user := NewKey[string]("user")
	a := AttributesFrom(WithAttributes(context.Background()))

	if v, ok := user.Get(a); ok || v != "" {
		t.Errorf("missing attribute: got %q, %v", v, ok)
	}

	user.Set(a, "ada")

	if v, ok := user.Get(a); !ok || v != "ada" {
		t.Errorf("got %q, %v", v, ok)
	}

	user.Set(a, "grace")

	if v, _ := user.Get(a); v != "grace" {
		t.Errorf("replaced value = %q", v)
	}

	if user.Name() != "user" {
		t.Errorf("Name() = %q", user.Name())
	}
}

func TestKeyOnNilAttributes(t *testing.T) {
	if v, ok := NewKey[int]("n").Get(nil); ok || v != 0 {
		t.Errorf("got %d, %v", v, ok)
	}
}

func TestKeyZeroValueAttributes(t *testing.T) {
	var a Attributes

	k := NewKey[int]("n")
	k.Set(&a, 7)

	if v, ok := k.Get(&a); !ok || v != 7 {
		t.Errorf("got %d, %v", v, ok)
	}
}

func TestKeyOfAnotherTypeReportsAbsent(t *testing.T) {
	var a Attributes

	NewKey[string]("n").Set(&a, "text")

	if v, ok := NewKey[int]("n").Get(&a); ok || v != 0 {
		t.Errorf("got %d, %v", v, ok)
	}

	if v, ok := NewKey[string]("n").Get(&a); !ok || v != "text" {
		t.Errorf("the value was disturbed: got %q, %v", v, ok)
	}
}

func TestKeysAreIndependentByName(t *testing.T) {
	var a Attributes

	NewKey[int]("a").Set(&a, 1)
	NewKey[int]("b").Set(&a, 2)

	if v, _ := NewKey[int]("a").Get(&a); v != 1 {
		t.Errorf("a = %d", v)
	}

	if v, _ := NewKey[int]("b").Get(&a); v != 2 {
		t.Errorf("b = %d", v)
	}
}

func TestKeyStoresInterfaceAndPointerTypes(t *testing.T) {
	var a Attributes

	k := NewKey[error]("err")
	if _, ok := k.Get(&a); ok {
		t.Error("an absent error attribute reported present")
	}

	k.Set(&a, context.Canceled)

	if v, ok := k.Get(&a); !ok || v != context.Canceled {
		t.Errorf("got %v, %v", v, ok)
	}
}

func TestKeyOfInterfaceTypeKeepsAStoredNil(t *testing.T) {
	var a Attributes

	k := NewKey[error]("err")
	k.Set(&a, nil)

	if v, ok := k.Get(&a); !ok || v != nil {
		t.Errorf("got %v, %v, want nil, true", v, ok)
	}

	if _, ok := NewKey[error]("other").Get(&a); ok {
		t.Error("an unset key reported present")
	}
}

func TestAStoredNilIsPresentOnlyForAKeyOfTheSameType(t *testing.T) {
	var a Attributes

	NewKey[error]("x").Set(&a, nil)

	if v, ok := NewKey[error]("x").Get(&a); !ok || v != nil {
		t.Errorf("Key[error]: got %v, %v, want nil, true", v, ok)
	}

	if v, ok := NewKey[fmt.Stringer]("x").Get(&a); ok || v != nil {
		t.Errorf("Key[fmt.Stringer]: got %v, %v, want nil, false", v, ok)
	}
}

func TestAStoredNilIsAbsentForAKeyOfTypeAny(t *testing.T) {
	var a Attributes

	NewKey[error]("x").Set(&a, nil)

	if v, ok := NewKey[any]("x").Get(&a); ok || v != nil {
		t.Errorf("Key[any]: got %v (%T), %v, want nil, false", v, v, ok)
	}
}

func TestAttemptDefaultsToOne(t *testing.T) {
	if n := Attempt(context.Background()); n != 1 {
		t.Errorf("Attempt = %d, want 1", n)
	}

	for _, n := range []int{0, -3} {
		if got := Attempt(WithAttempt(context.Background(), n)); got != 1 {
			t.Errorf("Attempt after WithAttempt(%d) = %d, want 1", n, got)
		}
	}
}

func TestWithAttemptOnDerivedContext(t *testing.T) {
	parent := WithAttempt(context.Background(), 1)
	second := WithAttempt(parent, 2)

	if n := Attempt(parent); n != 1 {
		t.Errorf("parent Attempt = %d, want 1", n)
	}

	if n := Attempt(second); n != 2 {
		t.Errorf("derived Attempt = %d, want 2", n)
	}
}

func TestAttributesConcurrentUse(t *testing.T) {
	ctx := WithAttributes(context.Background())
	a := AttributesFrom(ctx)
	count := NewKey[int]("count")

	var wg sync.WaitGroup

	for i := range 50 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			count.Set(AttributesFrom(ctx), i)
			count.Get(a)
			NewKey[string]("s").Set(a, "x")
			Attempt(WithAttempt(ctx, i+1))
		}()
	}

	wg.Wait()

	if _, ok := count.Get(a); !ok {
		t.Error("count missing after concurrent writes")
	}
}

func TestWithAttributesConcurrentInstallOnSharedParent(t *testing.T) {
	ctx := WithAttributes(context.Background())

	var wg sync.WaitGroup

	for range 20 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if AttributesFrom(WithAttributes(ctx)) != AttributesFrom(ctx) {
				t.Error("Attributes differ")
			}
		}()
	}

	wg.Wait()
}

func TestAttemptClampBoundary(t *testing.T) {
	for n, want := range map[int]int{-1: 1, 0: 1, 1: 1, 2: 2} {
		if got := Attempt(WithAttempt(context.Background(), n)); got != want {
			t.Errorf("Attempt(WithAttempt(%d)) = %d, want %d", n, got, want)
		}
	}
}
