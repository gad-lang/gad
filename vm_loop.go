package gad

import (
	"fmt"
	"sync/atomic"

	"github.com/gad-lang/gad/token"
)

func (vm *VM) loop() {
	var op Opcode
VMLoop:
	for atomic.LoadInt64(&vm.abort) == 0 {
		vm.ip++
		op = Opcode(vm.curInsts[vm.ip])
		switch op {
		case OpConstant:
			cidx := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			obj := vm.constants[cidx]
			vm.stack[vm.sp] = obj
			vm.sp++
			vm.ip += 2
		case OpGetLocal:
			localIdx := int(vm.curInsts[vm.ip+1])
			value := vm.stack[vm.curFrame.basePointer+localIdx]
			if v, ok := value.(*ObjectPtr); ok {
				value = *v.Value
			}
			vm.stack[vm.sp] = value
			vm.sp++
			vm.ip++
		case OpSetLocal:
			localIndex := int(vm.curInsts[vm.ip+1])
			value := vm.stack[vm.sp-1]
			index := vm.curFrame.basePointer + localIndex
			if v, ok := vm.stack[index].(*ObjectPtr); ok {
				*v.Value = value
			} else {
				vm.stack[index] = value
			}
			vm.sp--
			vm.stack[vm.sp] = nil
			vm.ip++
		case OpBinary:
			tok := token.Token(vm.curInsts[vm.ip+1])
			left, right := vm.stack[vm.sp-2], vm.stack[vm.sp-1]

			var before int64
			if vm.allocOn {
				before = allocSize(left)
			}
			value, err := vm.callBinaryOp(tok, left, right)

			if err == nil {
				if vm.allocOn {
					vm.chargeGrowth(before, left, value)
				}
				vm.stack[vm.sp-2] = value
				vm.sp--
				vm.stack[vm.sp] = nil
				vm.ip++
				continue
			}
			if err == ErrInvalidOperator {
				err = ErrInvalidOperator.NewError(tok.String())
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpBroadcast:
			// Stack: [left, right] or, with options (`a.op(b; …)`), [left, right,
			// the named arguments].
			tok := token.Token(vm.curInsts[vm.ip+1])
			var options BinOpOptions
			if vm.curInsts[vm.ip+2] != 0 {
				kva, _ := vm.stack[vm.sp-1].(KeyValueArray)
				options = BinOpOptionsOf(kva)
				vm.sp--
				vm.stack[vm.sp] = nil
			}
			left, right := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
			value, err := Broadcast(vm, tok, left, right, options)
			if err == nil {
				vm.stack[vm.sp-2] = value
				vm.sp--
				vm.stack[vm.sp] = nil
				vm.ip += 2
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpAssign:
			// `obj :: type` -> obj when assignable, else throw a type error.
			obj, typ := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
			value, err := AssignToType(vm, obj, typ)
			if err == nil {
				vm.stack[vm.sp-2] = value
				vm.sp--
				vm.stack[vm.sp] = nil
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpAssignTransformStrict:
			// `obj :> type` -> obj transformed into a class, an enum value or an
			// interface, else throw.
			value, err := AssignToTypeTransformStrict(vm, vm.stack[vm.sp-2], vm.stack[vm.sp-1])
			if err == nil {
				vm.stack[vm.sp-2] = value
				vm.sp--
				vm.stack[vm.sp] = nil
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpAssignTransform:
			// `obj ::> type` -> converted obj, else throw.
			obj, typ := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
			if callee, ok := transformCallee(typ); ok && !typedArrayToArray(obj, typ) {
				// `obj ::> typ` == typ(obj), dispatched through the stack-based call
				// path so no argument array is allocated — the cost equals a direct
				// call. A compiled transformer goes through xOpCallCompiled: rearrange
				// the stack [obj, typ] into the call layout [callee, arg] and push its
				// frame; it resumes via OpReturn, whose parent-ip fix-up skips operands
				// only for the 3-byte call opcodes, so a 1-byte OpAssignTransform lands
				// on the next instruction. A builtin type (or any other synchronous
				// callable) is invoked with DoCall directly — xOpCallObject cannot be
				// reused here because it hard-advances the ip past a 3-byte call's
				// operands — reusing the stack slot that already holds obj as the
				// 1-element args, then placing the result inline.
				if cf, isCf := callee.(*CompiledFunction); isCf {
					vm.stack[vm.sp-2] = callee
					vm.stack[vm.sp-1] = obj
					if err := vm.xOpCallCompiled(cf, 1, 0); err == nil {
						continue
					} else if err = vm.throwGenErr(err); err != nil {
						vm.err = err
						return
					}
					continue
				}
				value, err := DoCall(callee, Call{VM: vm, Args: Args{vm.stack[vm.sp-2 : vm.sp-1]}})
				if err == nil {
					vm.stack[vm.sp-2] = value
					vm.sp--
					vm.stack[vm.sp] = nil
					continue
				}
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
				continue
			}
			value, err := AssignToTypeTransform(vm, obj, typ)
			if err == nil {
				vm.stack[vm.sp-2] = value
				vm.sp--
				vm.stack[vm.sp] = nil
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpExtendModule:
			data := vm.stack[vm.sp-1]
			if u, _ := data.(IndexSetterUpdater); u != nil {
				ms := vm.CurrentModuleSpec()
				module := vm.modulesCache[ms.Index]
				if module == nil {
					module = NewModule(ms)
					vm.modulesCache[ms.Index] = module
				}
				u.UpdateIndexSetter(module)
			} else if err := vm.throwGenErr(ErrType.NewErrorf("%s can't updates Module", data.Type().FullName())); err != nil {
				vm.err = err
				return
			}
		case OpExtendModuleConst:
			data := vm.stack[vm.sp-1]
			if d, _ := data.(Dict); d != nil {
				ms := vm.CurrentModuleSpec()
				module := vm.modulesCache[ms.Index]
				if module == nil {
					module = NewModule(ms)
					vm.modulesCache[ms.Index] = module
				}
				for k, v := range d {
					module.SetConst(k, v)
				}
			} else if err := vm.throwGenErr(ErrType.NewErrorf("%s can't extend Module consts", data.Type().FullName())); err != nil {
				vm.err = err
				return
			}
		case OpSelfAssign:
			tok := token.Token(vm.curInsts[vm.ip+1])
			left, right := vm.stack[vm.sp-2], vm.stack[vm.sp-1]

			var before int64
			if vm.allocOn {
				before = allocSize(left)
			}
			value, err := vm.callSelfAssignOp(tok, left, right)

			if err == nil {
				if vm.allocOn {
					vm.chargeGrowth(before, left, value)
				}
				vm.stack[vm.sp-2] = value
				vm.sp--
				vm.stack[vm.sp] = nil
				vm.ip++
				continue
			}
			if err == ErrInvalidOperator {
				err = ErrInvalidOperator.NewError(tok.String())
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpSelfAssignN:
			// Fused spread self-assign: `target ++= e1, …, en`. The target is at
			// stack[sp-1-n] and the n right-hand values sit above it. Instead of
			// materializing an intermediate Array (OpArray) the n values are handed
			// to the operator as a BORROWED view over the VM stack. This aliases
			// live stack memory, so the compiler only emits OpSelfAssignN for the
			// spread operators (`++=`), whose handlers copy the elements out and do
			// not retain the slice. Any handler reached here must keep that
			// contract (see doc/operators.md and doc/embedding.md).
			tok := token.Token(vm.curInsts[vm.ip+1])
			n := int(vm.curInsts[vm.ip+2])
			tp := vm.sp - 1 - n
			rhs := Array(vm.stack[tp+1 : vm.sp])
			target := vm.stack[tp]
			var before int64
			if vm.allocOn {
				before = allocSize(target)
			}
			value, err := vm.callSelfAssignOp(tok, target, rhs)
			if err == nil {
				if vm.allocOn {
					vm.chargeGrowth(before, target, value)
				}
				for i := tp + 1; i < vm.sp; i++ {
					vm.stack[i] = nil
				}
				vm.stack[tp] = value
				vm.sp = tp + 1
				vm.ip += 2
				continue
			}
			if err == ErrInvalidOperator {
				err = ErrInvalidOperator.NewError(tok.String())
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpAndJump:
			if vm.stack[vm.sp-1].IsFalsy() {
				pos := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
				vm.ip = pos - 1
				continue
			}
			vm.stack[vm.sp-1] = nil
			vm.sp--
			vm.ip += 2
		case OpOrJump:
			if vm.stack[vm.sp-1].IsFalsy() {
				vm.stack[vm.sp-1] = nil
				vm.sp--
				vm.ip += 2
				continue
			}
			pos := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			vm.ip = pos - 1
		case OpJumpNil:
			if vm.stack[vm.sp-1] != Nil && !vm.stack[vm.sp-1].Equal(Nil) {
				vm.ip += 2
				continue
			}
			pos := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			vm.ip = pos - 1
		case OpJumpNotNil:
			if vm.stack[vm.sp-1] == Nil || vm.stack[vm.sp-1].Equal(Nil) {
				vm.sp--
				vm.ip += 2
				continue
			}
			pos := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			vm.ip = pos - 1
		case OpJumpNotNo:
			if f, ok := vm.stack[vm.sp-1].(Flag); ok && !bool(f) {
				vm.sp--
				vm.ip += 2
				continue
			}
			pos := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			vm.ip = pos - 1
		case OpIsNil:
			v := vm.stack[vm.sp-1]
			if v == Nil {
				vm.stack[vm.sp-1] = True
			} else {
				niler, _ := v.(Niler)
				vm.stack[vm.sp-1] = Bool(niler != nil && niler.IsNil())
			}
		case OpNotIsNil:
			v := vm.stack[vm.sp-1]
			if v == Nil {
				vm.stack[vm.sp-1] = False
			} else {
				niler, _ := v.(Niler)
				vm.stack[vm.sp-1] = Bool(niler == nil || !niler.IsNil())
			}
		case OpEqual:
			left, right := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
			vm.stack[vm.sp-2] = Bool(left.Equal(right))
			vm.sp--
			vm.stack[vm.sp] = nil
		case OpNotEqual:
			left, right := vm.stack[vm.sp-2], vm.stack[vm.sp-1]

			switch left := left.(type) {
			case Int:
				vm.stack[vm.sp-2] = Bool(!left.Equal(right))
			case Str:
				vm.stack[vm.sp-2] = Bool(!left.Equal(right))
			case Float:
				vm.stack[vm.sp-2] = Bool(!left.Equal(right))
			case Bool:
				vm.stack[vm.sp-2] = Bool(!left.Equal(right))
			case Uint:
				vm.stack[vm.sp-2] = Bool(!left.Equal(right))
			case Char:
				vm.stack[vm.sp-2] = Bool(!left.Equal(right))
			default:
				vm.stack[vm.sp-2] = Bool(!left.Equal(right))
			}
			vm.sp--
			vm.stack[vm.sp] = nil
		case OpTrue:
			vm.stack[vm.sp] = True
			vm.sp++
		case OpFalse:
			vm.stack[vm.sp] = False
			vm.sp++
		case OpYes:
			vm.stack[vm.sp] = Yes
			vm.sp++
		case OpNo:
			vm.stack[vm.sp] = No
			vm.sp++
		case OpCall:
			err := vm.xOpCall()
			if err == nil {
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpCallName:
			err := vm.xOpCallName()
			if err == nil {
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpSetReturn:
			localIdx := int(vm.curInsts[vm.ip+1])
			idx := vm.curFrame.basePointer + localIdx
			value := vm.stack[idx]
			if ptr, _ := value.(*ObjectPtr); ptr != nil {
				vm.curFrame.fn.Return = ptr
			} else {
				vm.curFrame.fn.Return = &ObjectPtr{Value: &vm.stack[idx]}
			}
			vm.ip++
			continue
		case OpSetReturnModule:
			var o Object = vm.modulesCache[vm.CurrentModuleSpec().Index]
			vm.curFrame.fn.Return = &ObjectPtr{Value: &o}
			continue
		case OpCheckReturn:
			// `func(…) <T>`: what is returned is of T, else throw.
			if vm.runFlags&RunFlagSkipReturnTypeCheck != 0 {
				continue
			}
			err := vm.checkReturn()
			if err == nil {
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpReturn:
			numRet := vm.curInsts[vm.ip+1]
			bp := vm.curFrame.basePointer
			if bp == 0 {
				bp = vm.curFrame.fn.NumLocals + 1
			}
			if res := vm.curFrame.fn.Return; res != nil {
				vm.stack[bp-1] = *res.Value
			} else if numRet == 1 {
				vm.stack[bp-1] = vm.stack[vm.sp-1]
			} else {
				vm.stack[bp-1] = Nil
			}

			for i := vm.sp - 1; i >= bp; i-- {
				vm.stack[i] = nil
			}

			vm.sp = bp
			if vm.frameIndex == 1 {
				return
			}
			// A boundary frame was pushed by VM.Call for a same-VM sub-run: run
			// its defers, then stop the loop so VM.Call resumes (it restores the
			// saved loop state and reads the result at bp-1).
			boundary := vm.curFrame.boundary
			vm.finalizeFrame(&vm.stack[bp-1])
			if boundary {
				return
			}
			parent := &(vm.frames[vm.frameIndex-2])
			vm.frameIndex--
			switch Opcode(parent.fn.Instructions[parent.ip]) {
			case OpCall, OpCallName, OpInitModule:
				// goto next instruction
				parent.ip += 2
			}
			vm.ip = parent.ip
			vm.curFrame = parent
			vm.curInsts = vm.curFrame.fn.Instructions
		case OpGetBuiltin:
			builtinIndex := BuiltinType(int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8)
			vm.stack[vm.sp] = vm.Builtins.builtins.Get(builtinIndex)
			vm.sp++
			vm.ip += 2
		case OpClosure:
			constIdx := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			fn := vm.constants[constIdx].(*CompiledFunction)
			numFree := int(vm.curInsts[vm.ip+3])
			free := make([]*ObjectPtr, numFree)
			for i := 0; i < numFree; i++ {
				switch freeVar := (vm.stack[vm.sp-numFree+i]).(type) {
				case *ObjectPtr:
					free[i] = freeVar
				default:
					temp := vm.stack[vm.sp-numFree+i]
					free[i] = &ObjectPtr{
						Value: &temp,
					}
				}
				vm.stack[vm.sp-numFree+i] = nil
			}
			vm.sp -= numFree
			// a closure is its function with what it captured: its name
			// too (a closure may be a class's method, registered by it)
			newFn := &CompiledFunction{
				pool:           fn.pool,
				FuncName:       fn.FuncName,
				AllowMethods:   fn.AllowMethods,
				ReturnVars:     fn.ReturnVars,
				NamedParamsMap: fn.NamedParamsMap,
				Instructions:   fn.Instructions,
				NumLocals:      fn.NumLocals,
				SourceMap:      fn.SourceMap,
				Free:           free,
				Params:         fn.Params,
				NamedParams:    fn.NamedParams,
				module:         fn.module,
				LocalNames:     fn.LocalNames,
				TypeParams:     fn.TypeParams,
				TypeDeps:       fn.TypeDeps,
			}
			vm.stack[vm.sp] = newFn
			vm.sp++
			vm.ip += 3
		case OpJump:
			vm.ip = (int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8) - 1
		case OpJumpFalsy:
			vm.sp--
			obj := vm.stack[vm.sp]
			vm.stack[vm.sp] = nil

			var falsy bool
			switch obj := obj.(type) {
			case Bool:
				falsy = obj.IsFalsy()
			case Int:
				falsy = obj.IsFalsy()
			case Uint:
				falsy = obj.IsFalsy()
			case Float:
				falsy = obj.IsFalsy()
			case Str:
				falsy = obj.IsFalsy()
			default:
				falsy = obj.IsFalsy()
			}
			if falsy {
				vm.ip = (int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8) - 1
				continue
			}
			vm.ip += 2
		case OpGetGlobal:
			cidx := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			index := vm.constants[cidx]
			var ret Object
			var err error
			ret, err = Val(vm.globals.IndexGet(vm, index))

			if err != nil {
				if err := vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
				continue
			}

			if ret == nil {
				vm.stack[vm.sp] = Nil
			} else {
				vm.stack[vm.sp] = ret
			}

			vm.ip += 2
			vm.sp++

		case OpSetGlobal:
			cidx := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			index := vm.constants[cidx]
			value := vm.stack[vm.sp-1]

			if v, ok := value.(*ObjectPtr); ok {
				value = *v.Value
			}

			if err := vm.globals.IndexSet(vm, index, value); err != nil {
				if err := vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
				continue
			}

			vm.ip += 2
			vm.sp--
			vm.stack[vm.sp] = nil
		case OpArray:
			numItems := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			if vm.allocOn {
				vm.Charge(int64(numItems) * slotSize)
			}
			arr := make(Array, numItems)
			copy(arr, vm.stack[vm.sp-numItems:vm.sp])
			vm.sp -= numItems
			vm.stack[vm.sp] = arr

			for i := vm.sp + 1; i < vm.sp+numItems+1; i++ {
				vm.stack[i] = nil
			}

			vm.sp++
			vm.ip += 2
		case OpMakeTypeUnionMeta:
			// The metadata on the top, the n member types under it: a
			// declared union with its `[k=v, …]` (`[m] type T <A|B>`).
			numItems := int(vm.curInsts[vm.ip+1])
			meta, _ := vm.stack[vm.sp-1].(KeyValueArray)
			vm.stack[vm.sp-1] = nil
			vm.sp--
			members := make([]Object, numItems)
			copy(members, vm.stack[vm.sp-numItems:vm.sp])
			vm.sp -= numItems
			for i := vm.sp; i < vm.sp+numItems; i++ {
				vm.stack[i] = nil
			}
			u := NewTypeUnion(members...)
			u.Meta = meta
			vm.stack[vm.sp] = u
			vm.sp++
			vm.ip++
		case OpMakeTypeUnion:
			// Pop the top n member types and build a *TypeUnion (an anonymous
			// `type <T1|T2|…>` value).
			numItems := int(vm.curInsts[vm.ip+1])
			members := make([]Object, numItems)
			copy(members, vm.stack[vm.sp-numItems:vm.sp])
			vm.sp -= numItems
			for i := vm.sp; i < vm.sp+numItems; i++ {
				vm.stack[i] = nil
			}
			vm.stack[vm.sp] = NewTypeUnion(members...)
			vm.sp++
			vm.ip++
		case OpInterfaceBind:
			// Stack: [iface, fn0, …, fn(n-1)]. Pop the n captured context-function
			// values and the interface below them; push the interface with those
			// values bound into its ContextFuncs.
			numItems := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			fns := make([]Object, numItems)
			copy(fns, vm.stack[vm.sp-numItems:vm.sp])
			for i := vm.sp - numItems; i < vm.sp; i++ {
				vm.stack[i] = nil
			}
			vm.sp -= numItems
			ifaceIdx := vm.sp - 1
			if iface, _ := vm.stack[ifaceIdx].(*Interface); iface != nil {
				vm.stack[ifaceIdx] = iface.BindContextFuncs(fns)
			}
			vm.ip += 2
		case OpInterfaceDefaults:
			// Stack: [iface, idx0, d0, …]. Pop the pairs and the interface below
			// them; push the interface with those defaults bound to its fields.
			numPairs := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			pairs := make([]Object, 2*numPairs)
			copy(pairs, vm.stack[vm.sp-2*numPairs:vm.sp])
			for i := vm.sp - 2*numPairs; i < vm.sp; i++ {
				vm.stack[i] = nil
			}
			vm.sp -= 2 * numPairs
			if iface, _ := vm.stack[vm.sp-1].(*Interface); iface != nil {
				vm.stack[vm.sp-1] = iface.BindDefaults(pairs)
			}
			vm.ip += 2
		case OpVarPtr:
			// Stack: [cell]. `&x`: wrap the variable's cell (the slot OpGetLocalPtr
			// / OpGetFreePtr promoted) into a ptr — a distinct value, so reading the
			// variable that holds it yields the pointer, not an alias.
			cell, _ := vm.stack[vm.sp-1].(*ObjectPtr)
			vm.stack[vm.sp-1] = NewVarPtr(cell, nil)
		case OpAddrOfIndex:
			// Stack: [target, key]. `&a.b` / `&a[i]`: a ptr to target[key].
			target, key := vm.stack[vm.sp-2], vm.stack[vm.sp-1]
			p, err := AddrOf(vm, target, key)
			if err != nil {
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
				continue
			}
			vm.stack[vm.sp-1] = nil
			vm.sp--
			vm.stack[vm.sp-1] = p
		case OpInterfaceExtends:
			// Stack: [iface, p0, …, p(n-1)]. Pop the n parent values (each an
			// interface or an array of them, flattened) and the interface below
			// them; push a copy extending those parents, resolved here where the
			// interface is declared.
			numItems := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			parents := make([]Object, numItems)
			copy(parents, vm.stack[vm.sp-numItems:vm.sp])
			for i := vm.sp - numItems; i < vm.sp; i++ {
				vm.stack[i] = nil
			}
			vm.sp -= numItems
			ifaceIdx := vm.sp - 1
			if iface, _ := vm.stack[ifaceIdx].(*Interface); iface != nil {
				bound, err := iface.BindExtends(parents)
				if err != nil {
					if err = vm.throwGenErr(err); err != nil {
						vm.err = err
						return
					}
					continue
				}
				vm.stack[ifaceIdx] = bound
			}
			vm.ip += 2
		case OpDict:
			numItems := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			if vm.allocOn {
				vm.Charge(int64(numItems) * slotSize)
			}
			kv := make(Dict)

			for i := vm.sp - numItems; i < vm.sp; i += 2 {
				key := vm.stack[i]
				value := vm.stack[i+1]
				kv[key.ToString()] = value
				vm.stack[i] = nil
				vm.stack[i+1] = nil
			}
			vm.sp -= numItems
			vm.stack[vm.sp] = kv
			vm.sp++
			vm.ip += 2
		case OpKeyValue:
			var (
				hasValue = int(vm.curInsts[vm.ip+1])
				kv       KeyValue
			)

			kv.K = vm.stack[vm.sp-1-hasValue]

			if hasValue == 1 {
				kv.V = vm.stack[vm.sp-1]
				vm.stack[vm.sp-1] = nil
			} else {
				kv.V = No
			}

			vm.sp -= 1 + hasValue
			vm.stack[vm.sp] = &kv

			vm.sp++
			vm.ip += 1
		case OpKeyValueArray:
			var (
				numItems = int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
				arr      = make(KeyValueArray, 0)
				err      error
			)
			if vm.allocOn {
				vm.Charge(int64(numItems) * 2 * slotSize)
			}

			for _, v := range vm.stack[vm.sp-numItems : vm.sp] {
				if err = arr.Append(vm, v); err != nil {
					if err := vm.throwGenErr(err); err != nil {
						vm.err = err
						return
					}
					continue VMLoop
				}
			}

			vm.sp -= numItems
			vm.stack[vm.sp] = arr

			for i := vm.sp + 1; i < vm.sp+numItems+1; i++ {
				vm.stack[i] = nil
			}

			vm.sp++
			vm.ip += 2
		case OpTextWriter:
			numSel := int(vm.curInsts[vm.ip+1])
			tp := vm.sp - 1 - numSel
			value, null, abort := vm.xIndexGet(numSel, vm.stack[tp], false)
			if abort {
				return
			}
			if null {
				continue VMLoop
			}
			vm.stack[tp] = value
			vm.sp = tp + 1
			vm.ip++
		case OpGetIndex:
			numSel := int(vm.curInsts[vm.ip+1])
			tp := vm.sp - 1 - numSel
			value, null, abort := vm.xIndexGet(numSel, vm.stack[tp], false)
			if abort {
				return
			}
			if null {
				continue VMLoop
			}
			vm.stack[tp] = value
			vm.sp = tp + 1
			vm.ip++
		case OpAddMethod, OpAddMethodOverride:
			numSel := int(vm.curInsts[vm.ip+1])
			numFuncs := int(vm.curInsts[vm.ip+2])
			tp := vm.sp - 1 - numSel - numFuncs
			value, null, abort := vm.xAddMethod(numSel, numFuncs,
				op == OpAddMethodOverride, vm.stack[tp])
			if abort {
				return
			}
			if null {
				continue VMLoop
			}
			vm.stack[tp] = value
			vm.sp = tp + 1
			vm.ip += 2
		case OpSetIndex:
			value := vm.stack[vm.sp-3]
			target := vm.stack[vm.sp-2]
			if is, _ := target.(IndexSetter); is != nil {
				index := vm.stack[vm.sp-1]
				if vm.allocOn {
					// a key new to a dict: its slots
					if d, ok := target.(Dict); ok {
						k := index.ToString()
						if _, has := d[k]; !has {
							vm.Charge(2*slotSize + int64(len(k)))
						}
					}
				}

				// Delegate to a stored property's setter when present; otherwise
				// (or for opt-out containers) perform a plain index set.
				done, err := vm.indexSetProp(is, index, value)
				if err == nil && !done {
					err = is.IndexSet(vm, index, value)
				}

				if err != nil {
					switch err {
					case ErrNotIndexAssignable:
						err = ErrNotIndexAssignable.NewError(is.Type().Name())
					case ErrIndexOutOfBounds:
						err = ErrIndexOutOfBounds.NewError(index.ToString())
					}
					if err = vm.throwGenErr(err); err != nil {
						vm.err = err
						return
					}
					continue
				}
			} else {
				if err := vm.throwGenErr(ErrNotIndexAssignable.NewError(target.Type().Name())); err != nil {
					vm.err = err
					return
				}
				continue
			}

			vm.stack[vm.sp-3] = nil
			vm.stack[vm.sp-2] = nil
			vm.stack[vm.sp-1] = nil
			vm.sp -= 3
		case OpSliceIndex:
			err := vm.xOpSliceIndex()
			if err == nil {
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpGetFree:
			freeIndex := int(vm.curInsts[vm.ip+1])
			vm.stack[vm.sp] = *vm.curFrame.freeVars[freeIndex].Value
			vm.sp++
			vm.ip++
		case OpSetFree:
			freeIndex := int(vm.curInsts[vm.ip+1])
			*vm.curFrame.freeVars[freeIndex].Value = vm.stack[vm.sp-1]
			vm.sp--
			vm.stack[vm.sp] = nil
			vm.ip++
		case OpGetLocalPtr:
			localIndex := int(vm.curInsts[vm.ip+1])
			var freeVar *ObjectPtr
			value := vm.stack[vm.curFrame.basePointer+localIndex]

			if obj, ok := value.(*ObjectPtr); ok {
				freeVar = obj
			} else {
				freeVar = &ObjectPtr{Value: &value}
				vm.stack[vm.curFrame.basePointer+localIndex] = freeVar
			}

			vm.stack[vm.sp] = freeVar
			vm.sp++
			vm.ip++
		case OpGetFreePtr:
			freeIndex := int(vm.curInsts[vm.ip+1])
			value := vm.curFrame.freeVars[freeIndex]
			vm.stack[vm.sp] = value
			vm.sp++
			vm.ip++
		case OpDefineLocal:
			localIndex := int(vm.curInsts[vm.ip+1])
			vm.stack[vm.curFrame.basePointer+localIndex] = vm.stack[vm.sp-1]
			vm.sp--
			vm.stack[vm.sp] = nil
			vm.ip++
		case OpNil:
			vm.stack[vm.sp] = Nil
			vm.sp++
		case OpStdIn:
			vm.stack[vm.sp] = vm.StdIn
			vm.sp++
		case OpStdOut:
			vm.stack[vm.sp] = vm.StdOut
			vm.sp++
		case OpStdErr:
			vm.stack[vm.sp] = vm.StdErr
			vm.sp++
		case OpDotName:
			vm.stack[vm.sp] = Str(vm.CurrentModuleSpec().Name)
			vm.sp++
		case OpDotFile:
			vm.stack[vm.sp] = Str(vm.currentSourceName())
			vm.sp++
		case OpPushSource:
			cidx := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			vm.ip += 2
			switch e := vm.constants[cidx].(type) {
			case SourceStackEntry:
				vm.sourceStack = append(vm.sourceStack, e)
			default:
				vm.sourceStack = append(vm.sourceStack, SourceName(e.ToString()))
			}
		case OpPopSource:
			if n := len(vm.sourceStack); n > 0 {
				vm.sourceStack[n-1] = nil
				vm.sourceStack = vm.sourceStack[:n-1]
			}
		case OpFiles:
			vm.stack[vm.sp] = vm.sourceFiles()
			vm.sp++
		case OpIsMain:
			vm.stack[vm.sp] = Bool(vm.CurrentModuleSpec().IsMain())
			vm.sp++
		case OpNotIsMain:
			vm.stack[vm.sp] = Bool(!vm.CurrentModuleSpec().IsMain())
			vm.sp++
		case OpModule:
			static := vm.CurrentModuleSpec()
			module := vm.modulesCache[static.Index]
			if module == nil {
				module = NewModule(static)
				vm.modulesCache[static.Index] = module
			}
			vm.stack[vm.sp] = module
			vm.sp++
		case OpGlobals:
			vm.stack[vm.sp] = vm.GetGlobals()
			vm.sp++
		case OpEnv:
			vm.stack[vm.sp] = vm.Env()
			vm.sp++
		case OpEnvGet:
			key := vm.stack[vm.sp-1]
			value, err := vm.Env().IndexGet(vm, key)
			if err != nil {
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
				continue
			}
			vm.stack[vm.sp-1] = value
		case OpEnvSet:
			cidx := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			vm.ip += 2
			key := vm.constants[cidx]
			value := vm.stack[vm.sp-1]
			vm.sp--
			vm.stack[vm.sp] = nil
			if err := vm.Env().IndexSet(vm, key, value); err != nil {
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
				continue
			}
		case OpDelete:
			keys := vm.stack[vm.sp-1]
			this := vm.stack[vm.sp-2]
			vm.stack[vm.sp-1] = nil
			vm.stack[vm.sp-2] = nil
			vm.sp -= 2
			id, _ := this.(IndexDeleter)
			if id == nil {
				if err := vm.throwGenErr(ErrNotIndexDeletable.NewError(this.Type().Name())); err != nil {
					vm.err = err
					return
				}
				continue
			}
			var delErr error
			if arr, ok := keys.(Array); ok {
				for _, k := range arr {
					if delErr = id.IndexDelete(vm, k); delErr != nil {
						break
					}
				}
			} else {
				delErr = id.IndexDelete(vm, keys)
			}
			if delErr != nil {
				if delErr = vm.throwGenErr(delErr); delErr != nil {
					vm.err = delErr
					return
				}
				continue
			}
		case OpCallee:
			vm.stack[vm.sp] = vm.curFrame.fn
			vm.sp++
		case OpArgs:
			vm.stack[vm.sp] = vm.curFrame.args
			vm.sp++
		case OpNamedArgs:
			vm.stack[vm.sp] = vm.curFrame.namedArgs
			vm.sp++
		case OpNamedParamValue:
			vm.stack[vm.sp-1] = vm.curFrame.namedArgs.GetValue(string(vm.stack[vm.sp-1].(Str)))
		case OpPop:
			vm.sp--
			vm.stack[vm.sp] = nil
		case OpIterInit:
			dst := vm.stack[vm.sp-1]

			if dst == Nil {
				vm.stack[vm.sp-1] = vm.acquireIter(&nilIteratorObject{})
				continue
			}

			if _, it, err := ToIterator(vm, dst, &NamedArgs{}); err != nil {
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
			} else if it != nil {
				vm.stack[vm.sp-1] = vm.acquireIter(it)
				continue
			}

			var err error = ErrNotIterable.NewError(dst.Type().Name())
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpIterNext:
			iterator := vm.stack[vm.sp-1].(*StateIteratorObject)
			hasMore, err := iterator.Read()
			if err != nil {
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
			}
			vm.stack[vm.sp-1] = Bool(hasMore)
			if !hasMore {
				// loop finished: the SIO has been consumed from the stack and the
				// internal :it local is dead, so a pooled one can be recycled.
				vm.releaseIter(iterator)
			}
		case OpIterNextElse:
			iterator := vm.stack[vm.sp-1].(*StateIteratorObject)
			truePos := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			falsePos := int(vm.curInsts[vm.ip+4]) | int(vm.curInsts[vm.ip+3])<<8
			vm.ip += 4

			hasMore, err := iterator.Read()
			if err != nil {
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					return
				}
			}

			vm.stack[vm.sp-1] = Bool(hasMore)

			if hasMore {
				vm.ip = truePos - 1
			} else {
				vm.releaseIter(iterator)
				vm.ip = falsePos - 1
			}
		case OpIterKey:
			iterator := vm.stack[vm.sp-1]
			val := iterator.(*StateIteratorObject).State.Entry.K
			vm.stack[vm.sp-1] = val
		case OpIterValue:
			iterator := vm.stack[vm.sp-1]
			val := iterator.(*StateIteratorObject).State.Entry.V
			vm.stack[vm.sp-1] = val
		case OpNamedParamsVar:
			vm.stack[vm.sp-1] = &NamedParamsVar{vm.stack[vm.sp-1]}
		case OpComputedValue:
			vm.stack[vm.sp-1] = &ComputedValue{CallerObject: vm.stack[vm.sp-1].(CallerObject)}
		case OpLoadModule:
			index := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
			value := vm.modulesCache[index]

			if value == nil {
				// module cache is empty, load the object from constants
				spec := vm.modules[index]
				module := NewModule(spec)
				vm.modulesCache[spec.Index] = module
				vm.stack[vm.sp] = module
				vm.sp++
				// load module by putting true for subsequent OpJumpFalsy
				// if module is a compiledFunction it will be called and result will be stored in module cache
				// if module is not a compiledFunction, copy of object will be stored in module cache
				vm.stack[vm.sp] = True
				vm.sp++
			} else {
				vm.stack[vm.sp] = value
				vm.sp++
				// no need to load the module, put false for subsequent OpJumpFalsy
				vm.stack[vm.sp] = False
				vm.sp++
			}

			vm.ip += 2
		case OpInitModule:
			err := vm.xOpInitModule()
			if err == nil {
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpSetupTry:
			vm.xOpSetupTry()
		case OpSetupCatch:
			vm.xOpSetupCatch()
		case OpSetupFinally:
			vm.xOpSetupFinally()
		case OpThrow:
			err := vm.xOpThrow()
			if err != nil {
				vm.err = err
				return
			}
		case OpFinalizer:
			upto := int(vm.curInsts[vm.ip+1])

			pos := vm.curFrame.errHandlers.findFinally(upto)
			if pos <= 0 {
				vm.ip++
				continue
			}
			// go to finally if set
			handler := vm.curFrame.errHandlers.last()
			// save current ip to come back to same position
			handler.returnTo = vm.ip
			// save current sp to come back to same position
			handler.sp = vm.sp
			// remove current error if any
			vm.curFrame.errHandlers.err = nil
			// set ip to finally's position
			vm.ip = pos - 1
		case OpUnary:
			err := vm.xOpUnary()
			if err == nil {
				continue
			}
			if err = vm.throwGenErr(err); err != nil {
				vm.err = err
				return
			}
		case OpToRawStr:
			vm.stack[vm.sp-1] = RawStr(vm.stack[vm.sp-1].ToString())
		case OpNoOp:
		default:
			vm.err = fmt.Errorf("unknown opcode %d", vm.curInsts[vm.ip])
			return
		}
	}
	vm.err = vm.abortErr()
}
