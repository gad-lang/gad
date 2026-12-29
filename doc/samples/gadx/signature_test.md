# signature_test

Typed signatures — what `@comp` and `@func` take and return.

A directive takes the whole signature of a Gad function: parameter types,
nullable ones (`x? T`: `nil` too), type parameters (`[T …]`) and return types
(`<T>`, `<T?>`, `<x? T, y U>`).

What a directive builds is markup, never checked against the type it declares; a
value it returns by `~ return` is.

Run these with:  gad test signature_test.gadx

## Components

### price

```gadx
price(value? int|float; currency? str = "R$")
```

### page

```gadx
page(rows Rows; offset int = 0)
```

## Functions

### position

```gadx
position(xs array, x) <int?>
```

### wrong

```gadx
wrong <int?>
```

### split

```gadx
split(text? str) <head? str, size int>
```

### total

```gadx
total[T int|float](v T) <T>
```

## Example — `signature_test.gadx`

```gadx
// a nullable parameter: `nil` is given, not left out
@comp price(value? int|float; currency? str = "R$")
	span {= currency ?? "" }{= value ?? "—" }

@test nullable_params
	! t.equal gadx.render(price(10)) "<span>R$10</span>"
	! t.equal gadx.render(price(nil)) "<span>R$—</span>"
	! t.equal gadx.render(price(10; currency=nil)) "<span>10</span>"

@test param_refused
	~~
	message := ""
	try { price("x") } catch err { message = str(err) }
	t.contains(message, "found str")
	~~

// a value returned by code: checked, `nil` accepted by the `?`
@func position(xs array, x) <int?>
	@for i, v in xs
		@if v == x
			~ return i
	~ return nil

@test nullable_return
	! t.equal position(["a", "b"], "b") 1
	! t.nil position(["a", "b"], "z")

@func wrong() <int?>
	~ return "x"

@test return_refused
	~~
	message := ""
	try { wrong() } catch err { message = str(err) }
	t.contains(message, "‹str› is not assignable to ‹int?›")
	~~

// several values, named: each checked, the array destructured
@func split(text? str) <head? str, size int>
	~ return text, len(text ?? "")

@test several_values
	~~
	head, size := split("gad")
	t.equal([head, size], ["gad", 3])
	t.equal(split(nil), [nil, 0])
	~~

// the markup a directive builds, whatever type it declares
@func total[T int|float](v T) <T>
	b {= v }

@test markup
	! t.equal gadx.render(total(5)) "<b>5</b>"

// the type of a function, by its header: named, in a parameter
~ const Rows = <(offset int, limit int) <array>>

@comp page(rows Rows; offset int = 0)
	ul
		@for row in rows(offset, 2)
			li {= row }

@test function_type
	~~
	names := ["a", "b", "c", "d"]
	t.equal(gadx.render(page((offset, limit) => names[offset:offset+limit]; offset=1)), "<ul><li>b</li><li>c</li></ul>")
	message := ""
	try { page((name str) => []) } catch err { message = str(err) }
	t.contains(message, "Rows")
	~~
```
