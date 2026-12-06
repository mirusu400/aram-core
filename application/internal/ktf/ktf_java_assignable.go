package ktf

import "strings"

const (
	ktfJavaClassInterface   = 0x0200
	ktfJavaAssignableDepth  = 64
	ktfJavaInterfaceMaximum = 256
)

// javaClassInterfaces reads the interface list a class declares: descriptor
// word 4 points at the class pointers and the high half of word 7 counts them.
func (r *Runtime) javaClassInterfaces(class uint32) ([]uint32, uint16, error) {
	classWords, err := r.ReadWords(class, 5)
	if err != nil {
		return nil, 0, err
	}
	descriptor, err := r.ReadWords(classWords[2], 9)
	if err != nil {
		return nil, 0, err
	}
	flags := uint16(descriptor[7])
	count := descriptor[7] >> 16
	if descriptor[4] == 0 || count == 0 || count > ktfJavaInterfaceMaximum {
		return nil, flags, nil
	}
	interfaces, err := r.ReadWords(descriptor[4], int(count))
	if err != nil {
		// A host-built class keeps other things in these words.
		return nil, flags, nil
	}
	return interfaces, flags, nil
}

// javaClassAssignable answers whether a value of class source may be used
// where target is expected, by the handset's rule (SPH-W8300, Java interface
// slot +0x10):
//
//   - the same class is assignable;
//   - an array is assignable to java/lang/Object and to an array class whose
//     element type it is assignable to, primitive elements having to match;
//   - an interface is searched for in the interface lists of the source and
//     of each of its ancestors, through super-interfaces;
//   - any other class is searched for in the source's parent chain, and
//     failing that matches a source class of the same name.
func (r *Runtime) javaClassAssignable(target, source uint32) (bool, error) {
	return r.javaClassAssignableDepth(target, source, 0)
}

func (r *Runtime) javaClassAssignableDepth(target, source uint32, depth int) (bool, error) {
	if target == source {
		return true, nil
	}
	if target == 0 || source == 0 || depth > ktfJavaAssignableDepth {
		return false, nil
	}
	sourceClass, err := r.InspectJavaClass(source)
	if err != nil {
		return false, err
	}
	// A target that does not read as a class can still be the very class
	// an ancestor is, so it is only compared by address.
	targetClass, targetErr := r.InspectJavaClass(target)
	if targetErr != nil {
		targetClass = JavaClass{Address: target}
	}
	if strings.HasPrefix(sourceClass.Name, "[") {
		return r.javaArrayAssignable(targetClass.Name, sourceClass.Name, depth)
	}
	if targetClass.AccessFlags&ktfJavaClassInterface != 0 {
		return r.javaClassImplements(target, source, depth)
	}
	for current, hops := sourceClass, 0; hops < 256; hops++ {
		if current.Address == target {
			return true, nil
		}
		if current.Parent == 0 {
			break
		}
		current, err = r.InspectJavaClass(current.Parent)
		if err != nil {
			return false, err
		}
	}
	return targetErr == nil && targetClass.Name == sourceClass.Name, nil
}

// javaClassImplements searches source and its ancestors for the interface.
func (r *Runtime) javaClassImplements(target, source uint32, depth int) (bool, error) {
	for current, hops := source, 0; current != 0 && hops < 256; hops++ {
		found, err := r.javaInterfaceListHas(target, current, depth)
		if err != nil || found {
			return found, err
		}
		class, err := r.InspectJavaClass(current)
		if err != nil {
			return false, err
		}
		current = class.Parent
	}
	return false, nil
}

func (r *Runtime) javaInterfaceListHas(target, class uint32, depth int) (bool, error) {
	if depth > ktfJavaAssignableDepth {
		return false, nil
	}
	interfaces, _, err := r.javaClassInterfaces(class)
	if err != nil {
		return false, err
	}
	for _, declared := range interfaces {
		if declared == target {
			return true, nil
		}
		if declared == 0 || declared == class {
			continue
		}
		found, err := r.javaInterfaceListHas(target, declared, depth+1)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// javaArrayAssignable applies the array rule to two class names. Element
// types are peeled off both together.
func (r *Runtime) javaArrayAssignable(target, source string, depth int) (bool, error) {
	if !strings.HasPrefix(target, "[") {
		return target == "java/lang/Object", nil
	}
	targetElement, sourceElement := target[1:], source[1:]
	targetName, targetIsClass := javaElementClassName(targetElement)
	sourceName, sourceIsClass := javaElementClassName(sourceElement)
	switch {
	case strings.HasPrefix(targetElement, "["):
		// The target is at least as deep as the source here.
		if !strings.HasPrefix(sourceElement, "[") {
			return false, nil
		}
		return r.javaArrayAssignable(targetElement, sourceElement, depth+1)
	case !targetIsClass:
		// A primitive element type has to be the same one.
		return targetElement == sourceElement, nil
	case strings.HasPrefix(sourceElement, "["):
		return targetName == "java/lang/Object", nil
	case !sourceIsClass:
		return false, nil
	}
	if targetName == sourceName {
		return true, nil
	}
	targetClass, sourceClass := r.JavaClasses[targetName], r.JavaClasses[sourceName]
	if targetClass == 0 || sourceClass == 0 {
		// A class nothing has loaded cannot be compared; the element's
		// declared name is all there is to go on.
		return targetName == "java/lang/Object", nil
	}
	return r.javaClassAssignableDepth(targetClass, sourceClass, depth+1)
}

// javaElementClassName names the class of an array element type written as
// "Lname;" and reports whether the element is a class at all.
func javaElementClassName(element string) (string, bool) {
	if len(element) >= 2 && element[0] == 'L' && element[len(element)-1] == ';' {
		return element[1 : len(element)-1], true
	}
	return "", false
}

// javaClassShaped reports whether address holds a class record: its first
// word points at its own second word, in title classes and host-built ones
// alike.
func (r *Runtime) javaClassShaped(address uint32) bool {
	if address == 0 {
		return false
	}
	first, err := r.ReadU32(address)
	if err != nil || first != address+4 {
		return false
	}
	_, err = r.InspectJavaClass(address)
	return err == nil
}
