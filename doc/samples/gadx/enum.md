# enum

Enums — `@enum IDENT ( … )`. The field body mirrors a `@var` declaration
(comma- or newline-separated `Name` / `Name = value`) and also accepts the
Gad enum extras `bit` (power-of-two) and a leading `+`/`-` sign. Defaulted
fields auto-increment from the previous one. `*Parent` gives the members of
another enum, and `**Expr` those of a dict or a `(; …)`. Render @main to see the values.

## Components

### main

## Enums

### Perm

### Color

### Flags

### Staff

## Example — `enum.gadx`

```gadx
// auto-incrementing, with one explicit value (later fields resume from it)
@enum Perm (Read, Write, Exec = 10, Delete)

// multi-line body, one field per line (like a grouped @var)
@enum Color (Red, Green, Blue)

// power-of-two flags; a field may combine earlier ones
@enum Flags (bit List, Detail, Create, Read = (List | Detail))

// the members of Perm, more of them with metadata, then the next value
@enum Staff (
	*Perm
	**{Audit: {value: 20, meta: {label: "Audits"}}}
	Approve
)

@main
	ul
		// a member exposes .value, .name and .index
		li Perm.Exec = {= Perm.Exec.value } (index {= Perm.Exec.index })
		li Perm.Delete = {= Perm.Delete.value }
		// index by member name
		li Color["Green"] = {= Color["Green"].value }
		// bit flags
		li Flags.Read = {= Flags.Read.value }
		// inherited, given, and the one after
		li Staff: {= Staff.Read.value } {= Staff.Audit.@meta } {= Staff.Approve.value }
		// iterate in declaration order
		li
			@for name, v in Perm
				span {= name }={= v.value };
```
