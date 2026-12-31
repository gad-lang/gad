package encoder

import (
	"fmt"

	"github.com/gad-lang/gad"
)

// Enum is serialized as its module index (resolved against the bytecode's
// modules on decode, like CompiledFunction), its name, and its values in
// declaration order — each a name plus the underlying int/uint object —; then,
// only when there is any, its metadata and its members', its parents
// and where its numbering ends. An enum written before is a reference to it
// (enumRef): a parent stays the module's enum it is, written once.
func init() {
	EnumV1.Encode = func(ctx *WriteContext, o any) (err error) {
		e := o.(*gad.Enum)

		if i, ok := ctx.enums[e]; ok {
			if err = ctx.WriteByte(enumRef); err != nil {
				return
			}
			if err = writeInt(ctx, i); err != nil {
				return
			}
			return ctx.WriteByte(FieldEOF)
		}

		if m := e.GetModule(); m != nil {
			if err = ctx.WriteByte(0); err != nil {
				return
			}
			if err = writeInt(ctx, m.Index); err != nil {
				return
			}
		}

		if err = ctx.WriteByte(1); err != nil {
			return
		}
		if err = writeString(ctx, e.Name()); err != nil {
			return
		}

		values := e.ToArray()
		if err = ctx.WriteByte(2); err != nil {
			return
		}
		if err = writeInt(ctx, len(values)); err != nil {
			return
		}
		for _, v := range values {
			ev := v.(*gad.EnumValue)
			if err = writeString(ctx, ev.Name); err != nil {
				return
			}
			if err = EncodeObject(ctx, ev.Value); err != nil {
				return
			}
		}

		if len(e.Meta) > 0 {
			if err = ctx.WriteByte(3); err != nil {
				return
			}
			if err = EncodeObject(ctx, e.Meta); err != nil {
				return
			}
		}
		for i, v := range values {
			meta := v.(*gad.EnumValue).Meta
			if len(meta) == 0 {
				continue
			}
			if err = ctx.WriteByte(4); err != nil {
				return
			}
			if err = writeInt(ctx, i); err != nil {
				return
			}
			if err = EncodeObject(ctx, meta); err != nil {
				return
			}
		}
		for _, p := range e.Parents {
			if err = ctx.WriteByte(5); err != nil {
				return
			}
			if err = EncodeObject(ctx, p); err != nil {
				return
			}
		}
		if t := e.Tail; t.Set {
			if err = ctx.WriteByte(6); err != nil {
				return
			}
			if err = writeInt64(ctx, t.Value); err != nil {
				return
			}
			if err = writeBool(ctx, t.Unsigned); err != nil {
				return
			}
			if err = writeBool(ctx, t.Bit); err != nil {
				return
			}
			if err = writeInt(ctx, t.BitPos); err != nil {
				return
			}
		}

		// numbered once whole, as the reader does: its parents before it
		if ctx.enums == nil {
			ctx.enums = map[*gad.Enum]int{}
		}
		ctx.enums[e] = len(ctx.enums)

		return ctx.WriteByte(FieldEOF)
	}

	EnumV1.Decode = func(ctx *ReadContext) (_ any, err error) {
		var (
			module *gad.ModuleSpec
			name   string
			names  []string
			vals   []gad.Object

			meta    gad.KeyValueArray
			metas   = map[int]gad.KeyValueArray{}
			parents []*gad.Enum
			tail    gad.EnumTail
			ref     *gad.Enum
		)

		err = DecodeFields(ctx, func(field uint8) (err error) {
			switch field {
			case 0:
				var idx int
				if idx, err = readInt(ctx); err != nil {
					return
				}
				module = ctx.Modules[idx]
			case 1:
				name, err = readString(ctx)
			case 2:
				var n int
				if n, err = readInt(ctx); err != nil {
					return
				}
				names = make([]string, n)
				vals = make([]gad.Object, n)
				for i := 0; i < n; i++ {
					if names[i], err = readString(ctx); err != nil {
						return
					}
					var v any
					if v, err = Decode(ctx); err != nil {
						return
					}
					vals[i] = v.(gad.Object)
				}
			case 3:
				meta, err = DecodeT[gad.KeyValueArray](ctx)
			case 4:
				var i int
				if i, err = readInt(ctx); err != nil {
					return
				}
				metas[i], err = DecodeT[gad.KeyValueArray](ctx)
			case 5:
				var p *gad.Enum
				if p, err = DecodeT[*gad.Enum](ctx); err != nil {
					return
				}
				parents = append(parents, p)
			case 6:
				tail.Set = true
				if tail.Value, err = readInt64(ctx); err != nil {
					return
				}
				if tail.Unsigned, err = readBool(ctx); err != nil {
					return
				}
				if tail.Bit, err = readBool(ctx); err != nil {
					return
				}
				tail.BitPos, err = readInt(ctx)
			case enumRef:
				var i int
				if i, err = readInt(ctx); err != nil {
					return
				}
				if i < 0 || i >= len(ctx.enums) {
					return fmt.Errorf("decode error: enum %d of %d", i, len(ctx.enums))
				}
				ref = ctx.enums[i]
			}
			return
		})
		if err != nil {
			return
		}

		if ref != nil {
			return ref, nil
		}
		e := gad.NewEnum(name, module)
		for i, vn := range names {
			e.AddValue(vn, vals[i])
			e.Values[vn].Meta = metas[i]
		}
		e.Meta, e.Parents, e.Tail = meta, parents, tail
		ctx.enums = append(ctx.enums, e)
		return e, nil
	}
}

// enumRef is the field of an enum written before: its number, in the order the
// enums end.
const enumRef = 7
