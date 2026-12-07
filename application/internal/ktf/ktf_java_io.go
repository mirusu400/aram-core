package ktf

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	shared "github.com/mirusu400/aram-core/runtime"
)

func (r *Runtime) handleInputStreamMethod(
	ctx context.Context,
	name, descriptor string,
) (result uint32, resultErr error) {
	instance, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	streamInstance := instance
	for depth := 0; depth < 64; depth++ {
		redirected := r.inputTargets[streamInstance]
		if redirected == 0 || redirected == streamInstance {
			break
		}
		streamInstance = redirected
	}
	if name != "<init>" && name != "close" {
		if err := r.refreshLocalSocketInput(streamInstance); err != nil {
			return 0, err
		}
	}
	stream := r.inputStreams[streamInstance]
	fileInstance := r.fileStreamTargets[streamInstance]
	streamLength := uint32(0)
	if stream != nil {
		streamLength = uint32(len(stream.data))
	}
	// Raptor represents a first-run read from a missing database record as
	// an empty byte array. Its AOT caller has no exception unwinding and reads
	// the boolean/integer defaults through DataInputStream before saving.
	if r.LenientMissingRead && stream != nil && streamLength == 0 &&
		streamInstance != instance && (name == "readBoolean" || name == "readInt") &&
		r.lwcClassName(streamInstance) == "java/io/ByteArrayInputStream" {
		return 0, nil
	}
	if name != "<init>" && name != "close" {
		length, finish, err := r.prepareKTFFileInput(streamInstance)
		if err != nil {
			return 0, err
		}
		if finish != nil {
			streamLength = length
			defer func() {
				if err := finish(); err != nil && resultErr == nil {
					result, resultErr = 0, err
				}
			}()
		}
	}
	readBytes := func(count uint32) ([]byte, bool, error) {
		if fileInstance != 0 {
			data, err := r.readKTFFileBytes(fileInstance, count)
			stream.position = r.files[fileInstance].position
			return data, uint32(len(data)) == count, err
		}
		if delegated, valueErr := r.shouldDelegateInputRead(streamInstance, "()I"); valueErr != nil {
			return nil, false, valueErr
		} else if delegated {
			data := make([]byte, count)
			for index := range data {
				value, valueErr := r.invokeDelegatedInputRead(
					ctx,
					streamInstance,
					"()I",
				)
				if valueErr != nil {
					return nil, false, valueErr
				}
				if value == ^uint32(0) {
					return nil, false, nil
				}
				data[index] = byte(value)
			}
			return data, true, nil
		}
		if stream == nil ||
			stream.position > uint32(len(stream.data)) ||
			count > uint32(len(stream.data))-stream.position {
			return nil, false, nil
		}
		data := stream.data[stream.position : stream.position+count]
		stream.position += count
		return data, true, nil
	}
	readArray := func(array, offset, count uint32) (uint32, error) {
		if fileInstance != 0 {
			value, err := r.readKTFFile(fileInstance, array, offset, count)
			stream.position = r.files[fileInstance].position
			return value, err
		}
		if delegated, valueErr := r.shouldDelegateInputRead(
			streamInstance,
			"([BII)I",
		); valueErr != nil {
			return 0, valueErr
		} else if delegated {
			return r.invokeDelegatedInputRead(
				ctx,
				streamInstance,
				"([BII)I",
				array,
				offset,
				count,
			)
		}
		if delegated, valueErr := r.shouldDelegateInputRead(streamInstance, "()I"); valueErr != nil {
			return 0, valueErr
		} else if delegated {
			return r.readApplicationInputStreamInto(
				ctx,
				streamInstance,
				array,
				offset,
				count,
			)
		}
		return r.readInputStreamInto(stream, array, offset, count)
	}
	switch name + descriptor {
	case "<init>()V":
		if stream == nil {
			r.inputStreams[instance] = &ktfInputStream{}
		}
		return 0, nil
	case "<init>([B)V", "<init>([BII)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if array == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		var data []byte
		if descriptor == "([BII)V" {
			offset, valueErr := r.parameter(3)
			if valueErr != nil {
				return 0, valueErr
			}
			count, valueErr := r.parameter(4)
			if valueErr != nil {
				return 0, valueErr
			}
			data, valueErr = r.readJavaByteArrayRange(array, offset, count)
			if valueErr != nil {
				return 0, valueErr
			}
		} else {
			data, valueErr = r.readJavaByteArray(array)
			if valueErr != nil {
				return 0, valueErr
			}
		}
		r.inputStreams[instance] = &ktfInputStream{data: data}
		return 0, nil
	case "<init>(Ljava/io/InputStream;)V":
		source, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if source == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		r.inputTargets[instance] = source
		return 0, nil
	case "available()I":
		if stream == nil || stream.position >= streamLength {
			return 0, nil
		}
		return streamLength - stream.position, nil
	case "read()I":
		if fileInstance != 0 {
			data, ok, err := readBytes(1)
			if err != nil {
				return 0, err
			}
			if !ok {
				return ^uint32(0), nil
			}
			return uint32(data[0]), nil
		}
		if stream == nil || stream.position >= uint32(len(stream.data)) {
			return ^uint32(0), nil
		}
		value := stream.data[stream.position]
		stream.position++
		return uint32(value), nil
	case "read([B)I":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if array == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		length, valueErr := r.javaArrayLength(array)
		if valueErr != nil {
			return 0, valueErr
		}
		return readArray(array, 0, length)
	case "read([BII)I":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if array == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		offset, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		count, valueErr := r.parameter(4)
		if valueErr != nil {
			return 0, valueErr
		}
		return readArray(array, offset, count)
	case "close()V":
		if _, local := r.socketServices[streamInstance]; local {
			return 0, r.closeLocalSocket(streamInstance)
		}
		delete(r.inputStreams, streamInstance)
		delete(r.inputTargets, instance)
		delete(r.fileStreamTargets, streamInstance)
		return 0, nil
	case "skip(J)J":
		if stream == nil || stream.position >= streamLength {
			return 0, nil
		}
		low, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		high, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		signed := int64(uint64(high)<<32 | uint64(low))
		if signed <= 0 {
			return r.javaLongResult(0), nil
		}
		requested := uint64(signed)
		remaining := uint64(streamLength) - uint64(stream.position)
		if requested > remaining {
			requested = remaining
		}
		stream.position += uint32(requested)
		return r.javaLongResult(requested), nil
	case "mark(I)V":
		// Streams are fully buffered in host memory, so the read-ahead limit
		// carries no obligation and every mark stays valid.
		if stream != nil {
			stream.mark = stream.position
		}
		return 0, nil
	case "markSupported()Z":
		if _, local := r.socketServices[streamInstance]; local {
			return 0, nil
		}
		return 1, nil
	case "reset()V":
		if _, local := r.socketServices[streamInstance]; local {
			return 0, r.raiseHostJavaException("java/io/IOException")
		}
		// reset returns to the last mark, not to the start. Rewinding to zero
		// silently desynchronised every subsequent read for titles that scan
		// a resource with mark/reset, which then decoded record lengths from
		// the wrong offset.
		if stream != nil {
			stream.position = stream.mark
		}
		return 0, nil
	case "readBoolean()Z", "readUnsignedByte()I":
		data, ok, valueErr := readBytes(1)
		if valueErr != nil {
			return 0, valueErr
		}
		if !ok {
			return r.raiseJavaException("java/io/EOFException", 0)
		}
		if name == "readBoolean" {
			return boolWord(data[0] != 0), nil
		}
		return uint32(data[0]), nil
	case "readByte()B":
		data, ok, valueErr := readBytes(1)
		if valueErr != nil {
			return 0, valueErr
		}
		if !ok {
			return r.raiseJavaException("java/io/EOFException", 0)
		}
		return uint32(int32(int8(data[0]))), nil
	case "readShort()S", "readUnsignedShort()I", "readChar()C":
		data, ok, valueErr := readBytes(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if !ok {
			return r.raiseJavaException("java/io/EOFException", 0)
		}
		value := binary.BigEndian.Uint16(data)
		if name == "readShort" {
			return uint32(int32(int16(value))), nil
		}
		return uint32(value), nil
	case "readInt()I", "readLong()J", "readFloat()F", "readDouble()D":
		count := uint32(4)
		if name == "readLong" || name == "readDouble" {
			count = 8
		}
		data, ok, valueErr := readBytes(count)
		if valueErr != nil {
			return 0, valueErr
		}
		if !ok {
			return r.raiseJavaException("java/io/EOFException", 0)
		}
		if count == 8 {
			return r.javaLongResult(binary.BigEndian.Uint64(data)), nil
		}
		return binary.BigEndian.Uint32(data), nil
	case "readUTF()Ljava/lang/String;",
		"readUTF(Ljava/io/DataInput;)Ljava/lang/String;":
		header, ok, valueErr := readBytes(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if !ok {
			return r.raiseJavaException("java/io/EOFException", 0)
		}
		data, ok, valueErr := readBytes(
			uint32(binary.BigEndian.Uint16(header)),
		)
		if valueErr != nil {
			return 0, valueErr
		}
		if !ok {
			return r.raiseJavaException("java/io/EOFException", 0)
		}
		value, valueErr := decodeKTFModifiedUTF8(data)
		if valueErr != nil {
			return r.raiseJavaException("java/io/UTFDataFormatException", 0)
		}
		return r.NewJavaString(value)
	case "readFully([B)V", "readFully([BII)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if array == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		offset := uint32(0)
		arrayLength, valueErr := r.javaArrayLength(array)
		if valueErr != nil {
			return 0, valueErr
		}
		count := arrayLength
		if descriptor == "([BII)V" {
			offset, valueErr = r.parameter(3)
			if valueErr != nil {
				return 0, valueErr
			}
			count, valueErr = r.parameter(4)
			if valueErr != nil {
				return 0, valueErr
			}
		}
		if offset > arrayLength || count > arrayLength-offset {
			return 0, r.raiseHostJavaException("java/lang/IndexOutOfBoundsException")
		}
		if count == 0 {
			return 0, nil
		}
		for completed := uint32(0); completed < count; {
			read, valueErr := readArray(
				array,
				offset+completed,
				count-completed,
			)
			if valueErr != nil {
				return 0, valueErr
			}
			if int32(read) < 0 {
				return r.raiseJavaException("java/io/EOFException", 0)
			}
			if read == 0 {
				return 0, fmt.Errorf(
					"KTF Java InputStream.read returned zero for a non-empty readFully request",
				)
			}
			if read > count-completed {
				return 0, fmt.Errorf(
					"KTF Java InputStream.read returned %d bytes for a %d-byte request",
					read,
					count-completed,
				)
			}
			completed += read
		}
		return 0, nil
	case "skipBytes(I)I":
		requested, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if int32(requested) <= 0 || stream == nil || stream.position >= streamLength {
			return 0, nil
		}
		remaining := streamLength - stream.position
		if requested > remaining {
			requested = remaining
		}
		stream.position += requested
		return requested, nil
	default:
		return 0, nil
	}
}

func decodeKTFModifiedUTF8(data []byte) (string, error) {
	units := make([]uint16, 0, len(data))
	for offset := 0; offset < len(data); {
		first := data[offset]
		switch {
		case first&0x80 == 0:
			units = append(units, uint16(first))
			offset++
		case first&0xe0 == 0xc0:
			if offset+1 >= len(data) || data[offset+1]&0xc0 != 0x80 {
				return "", fmt.Errorf(
					"malformed modified UTF-8 at byte %d",
					offset,
				)
			}
			units = append(
				units,
				uint16(first&0x1f)<<6|uint16(data[offset+1]&0x3f),
			)
			offset += 2
		case first&0xf0 == 0xe0:
			if offset+2 >= len(data) ||
				data[offset+1]&0xc0 != 0x80 ||
				data[offset+2]&0xc0 != 0x80 {
				return "", fmt.Errorf(
					"malformed modified UTF-8 at byte %d",
					offset,
				)
			}
			units = append(
				units,
				uint16(first&0x0f)<<12|
					uint16(data[offset+1]&0x3f)<<6|
					uint16(data[offset+2]&0x3f),
			)
			offset += 3
		default:
			return "", fmt.Errorf(
				"malformed modified UTF-8 at byte %d",
				offset,
			)
		}
	}
	return string(utf16.Decode(units)), nil
}

func (r *Runtime) shouldDelegateInputRead(
	instance uint32,
	descriptor string,
) (bool, error) {
	if instance == 0 {
		return false, nil
	}
	guard := fmt.Sprintf("%08x:read%s", instance, descriptor)
	if r.redispatchActive[guard] {
		return false, nil
	}
	words, err := r.ReadWords(instance, 2)
	if err != nil {
		return false, err
	}
	methodAddress, err := r.resolveJavaMethod(words[1], "read", descriptor)
	if err != nil {
		return false, nil
	}
	method, err := r.InspectJavaMethod(methodAddress)
	if err != nil {
		return false, err
	}
	if method.Body == 0 {
		return false, nil
	}
	_, isHostMethod := r.hostCalls[method.Body&^1]
	return !isHostMethod, nil
}

func (r *Runtime) invokeDelegatedInputRead(
	ctx context.Context,
	instance uint32,
	descriptor string,
	args ...uint32,
) (uint32, error) {
	guard := fmt.Sprintf("%08x:read%s", instance, descriptor)
	if r.redispatchActive == nil {
		r.redispatchActive = make(map[string]bool)
	}
	r.redispatchActive[guard] = true
	value, err := r.invokeJavaVirtual(ctx, instance, "read", descriptor, args...)
	delete(r.redispatchActive, guard)
	return value, err
}

func (r *Runtime) readApplicationInputStreamInto(
	ctx context.Context,
	instance, array, offset, count uint32,
) (uint32, error) {
	length, err := r.javaArrayLength(array)
	if err != nil {
		return 0, err
	}
	if offset > length || count > length-offset {
		return 0, r.raiseHostJavaException("java/lang/IndexOutOfBoundsException")
	}
	if count == 0 {
		return 0, nil
	}
	fields, err := r.ReadU32(array)
	if err != nil {
		return 0, err
	}
	for read := uint32(0); read < count; read++ {
		value, valueErr := r.invokeDelegatedInputRead(ctx, instance, "()I")
		if valueErr != nil {
			if read == 0 {
				return 0, valueErr
			}
			isIOException, matchErr := r.inputReadIOException(valueErr)
			if matchErr != nil {
				return 0, matchErr
			}
			if !isIOException {
				return 0, valueErr
			}
			return read, nil
		}
		if value == ^uint32(0) {
			if read == 0 {
				return ^uint32(0), nil
			}
			return read, nil
		}
		byteValue := []byte{byte(value)}
		if err := r.CPU.WriteMemory(fields+8+offset+read, byteValue); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func (r *Runtime) inputReadIOException(err error) (bool, error) {
	var exception *ktfUnhandledJavaException
	if !errors.As(err, &exception) {
		return false, nil
	}
	ioException, classErr := r.EnsureJavaClass("java/io/IOException")
	if classErr != nil {
		return false, classErr
	}
	return r.javaExceptionMatches(exception.name, ioException)
}

func (r *Runtime) readInputStreamInto(
	stream *ktfInputStream,
	array, offset, count uint32,
) (uint32, error) {
	length, err := r.javaArrayLength(array)
	if err != nil {
		return 0, err
	}
	if offset > length || count > length-offset {
		return 0, r.raiseHostJavaException("java/lang/IndexOutOfBoundsException")
	}
	if count == 0 {
		return 0, nil
	}
	if stream == nil || stream.position >= uint32(len(stream.data)) {
		return ^uint32(0), nil
	}
	remaining := uint32(len(stream.data)) - stream.position
	if count > remaining {
		count = remaining
	}
	fields, err := r.ReadU32(array)
	if err != nil {
		return 0, err
	}
	if err := r.CPU.WriteMemory(
		fields+8+offset,
		stream.data[stream.position:stream.position+count],
	); err != nil {
		return 0, err
	}
	stream.position += count
	return count, nil
}

func (r *Runtime) handleInputStreamReaderMethod(
	name, descriptor string,
) (uint32, error) {
	instance, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	switch name + descriptor {
	case "<init>()V":
		return 0, nil
	case "<init>(Ljava/lang/Object;)V":
		lock, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if lock == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		return 0, nil
	case "<init>(Ljava/io/InputStream;)V",
		"<init>(Ljava/io/InputStream;Ljava/lang/String;)V":
		source, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if source == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		encoding := shared.EncodingEUCKR
		if descriptor == "(Ljava/io/InputStream;Ljava/lang/String;)V" {
			encodingValue, valueErr := r.parameter(3)
			if valueErr != nil {
				return 0, valueErr
			}
			if encodingValue == 0 {
				return 0, r.raiseHostJavaException("java/lang/NullPointerException")
			}
			var supported bool
			encoding, supported = lookupJavaCharsetEncoding(
				r.javaStringValue(encodingValue),
			)
			if !supported {
				return 0, r.raiseHostJavaException("java/io/UnsupportedEncodingException")
			}
		}
		r.inputTargets[instance] = source
		if err := r.WriteJavaFieldWord(
			instance,
			0,
			ktfJavaTextEncodingWord(encoding),
		); err != nil {
			return 0, err
		}
		if err := r.WriteJavaFieldWord(instance, 4, 0); err != nil {
			return 0, err
		}
		return 0, nil
	case "read()I":
		source := r.inputReaderSource(instance)
		stream := r.inputStreams[source]
		if stream == nil {
			return ^uint32(0), nil
		}
		characters, next, valueErr := r.decodeInputStreamReaderChars(instance, stream, 1)
		if valueErr != nil {
			return 0, valueErr
		}
		if len(characters) == 0 {
			return ^uint32(0), nil
		}
		stream.position = next
		return uint32(characters[0]), nil
	case "read([C)I":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if array == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		length, valueErr := r.javaArrayLength(array)
		if valueErr != nil {
			return 0, valueErr
		}
		return r.readInputStreamReaderChars(instance, array, 0, length)
	case "read([CII)I":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if array == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		offset, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		count, valueErr := r.parameter(4)
		if valueErr != nil {
			return 0, valueErr
		}
		return r.readInputStreamReaderChars(instance, array, offset, count)
	case "ready()Z":
		stream := r.inputStreams[r.inputReaderSource(instance)]
		pending, _ := r.readJavaFieldWord(instance, 4)
		return boolWord(
			pending != 0 ||
				(stream != nil && stream.position < uint32(len(stream.data))),
		), nil
	case "skip(J)J":
		low, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		high, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		requested := int64(uint64(high)<<32 | uint64(low))
		if requested <= 0 {
			return r.javaLongResult(0), nil
		}
		stream := r.inputStreams[r.inputReaderSource(instance)]
		if stream == nil {
			return r.javaLongResult(0), nil
		}
		count := uint64(requested)
		if count > math.MaxUint32 {
			count = math.MaxUint32
		}
		characters, next, valueErr := r.decodeInputStreamReaderChars(
			instance,
			stream,
			uint32(count),
		)
		if valueErr != nil {
			return 0, valueErr
		}
		stream.position = next
		return r.javaLongResult(uint64(len(characters))), nil
	case "close()V":
		delete(r.inputStreams, r.inputReaderSource(instance))
		delete(r.inputTargets, instance)
		return 0, nil
	case "markSupported()Z":
		return 0, nil
	case "mark(I)V", "reset()V":
		// Readers over EUC-KR byte streams do not support repositioning.
		return 0, r.raiseHostJavaException("java/io/IOException")
	default:
		return 0, nil
	}
}

// handleOutputStreamWriterMethod encodes characters into the charset chosen
// by its constructor and writes them to the wrapped byte stream.
func (r *Runtime) handleOutputStreamWriterMethod(
	name, descriptor string,
) (uint32, error) {
	instance, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	target := instance
	if redirected := r.outputTargets[instance]; redirected != 0 {
		target = redirected
	}
	encodingWord, _ := r.readJavaFieldWord(instance, 0)
	encoding := ktfJavaTextEncodingFromWord(encodingWord)
	appendText := func(value string) error {
		data, encodeErr := r.Services.Text.Encode(
			value,
			encoding,
		)
		if encodeErr != nil {
			return encodeErr
		}
		return r.appendOutputBytes(r.outputStreamTarget(target), data)
	}
	switch name + descriptor {
	case "<init>()V":
		return 0, nil
	case "<init>(Ljava/lang/Object;)V":
		lock, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if lock == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		return 0, nil
	case "<init>(Ljava/io/OutputStream;)V",
		"<init>(Ljava/io/OutputStream;Ljava/lang/String;)V":
		redirected, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if redirected == 0 {
			return 0, r.raiseHostJavaException("java/lang/NullPointerException")
		}
		encoding = shared.EncodingEUCKR
		if descriptor == "(Ljava/io/OutputStream;Ljava/lang/String;)V" {
			encodingValue, valueErr := r.parameter(3)
			if valueErr != nil {
				return 0, valueErr
			}
			if encodingValue == 0 {
				return 0, r.raiseHostJavaException("java/lang/NullPointerException")
			}
			var supported bool
			encoding, supported = lookupJavaCharsetEncoding(
				r.javaStringValue(encodingValue),
			)
			if !supported {
				return 0, r.raiseHostJavaException("java/io/UnsupportedEncodingException")
			}
		}
		r.outputTargets[instance] = redirected
		if err := r.WriteJavaFieldWord(
			instance,
			0,
			ktfJavaTextEncodingWord(encoding),
		); err != nil {
			return 0, err
		}
		return 0, nil
	case "write(I)V", "write(C)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		return 0, appendText(string(rune(uint16(value))))
	case "write(Ljava/lang/String;)V":
		text, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		return 0, appendText(r.javaStringValue(text))
	case "write(Ljava/lang/String;II)V":
		text, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		offset, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		count, valueErr := r.parameter(4)
		if valueErr != nil {
			return 0, valueErr
		}
		codeUnits := utf16.Encode([]rune(r.javaStringValue(text)))
		if uint64(offset)+uint64(count) > uint64(len(codeUnits)) {
			return 0, r.raiseHostJavaException(
				"java/lang/IndexOutOfBoundsException",
			)
		}
		return 0, appendText(string(utf16.Decode(
			codeUnits[offset : offset+count],
		)))
	case "write([C)V", "write([CII)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		offset := uint32(0)
		count, valueErr := r.javaArrayLength(array)
		if valueErr != nil {
			return 0, valueErr
		}
		if descriptor == "([CII)V" {
			offset, valueErr = r.parameter(3)
			if valueErr != nil {
				return 0, valueErr
			}
			count, valueErr = r.parameter(4)
			if valueErr != nil {
				return 0, valueErr
			}
		}
		text, valueErr := r.javaCharArrayArgument(
			array, offset, count,
			"java/lang/IndexOutOfBoundsException",
		)
		if valueErr != nil {
			return 0, valueErr
		}
		return 0, appendText(text)
	case "flush()V", "close()V":
		return 0, nil
	default:
		return 0, nil
	}
}

// handlePrintStreamMethod implements CLDC PrintStream on top of the same
// byte sinks used by OutputStream and file streams. PrintStream writes are
// immediate in this runtime, so flush has no buffered work; encoding or file
// errors set the stream's trouble flag instead of escaping as IOExceptions.
func (r *Runtime) handlePrintStreamMethod(
	name, descriptor string,
) (uint32, error) {
	instance, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	target := instance
	for depth := 0; depth < 64; depth++ {
		redirected := r.outputTargets[target]
		if redirected == 0 || redirected == target {
			break
		}
		target = redirected
	}
	appendBytes := func(data []byte) {
		if err := r.appendOutputBytes(target, data); err != nil {
			r.printStreamErrors[instance] = true
		}
	}
	appendText := func(value string) {
		data, encodeErr := r.Services.Text.Encode(
			value,
			shared.EncodingEUCKR,
		)
		if encodeErr != nil {
			r.printStreamErrors[instance] = true
			return
		}
		appendBytes(data)
	}
	printValue := func() (string, error) {
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return "", valueErr
		}
		switch descriptor {
		case "(Ljava/lang/Object;)V":
			return r.javaObjectString(value), nil
		case "(Ljava/lang/String;)V":
			return r.javaStringValue(value), nil
		case "([C)V":
			if value == 0 {
				return "", r.raiseHostJavaException(
					"java/lang/NullPointerException",
				)
			}
			length, lengthErr := r.javaArrayLength(value)
			if lengthErr != nil {
				return "", lengthErr
			}
			return r.readJavaCharArrayRange(value, 0, length)
		case "(Z)V":
			if value != 0 {
				return "true", nil
			}
			return "false", nil
		case "(C)V":
			return string(rune(uint16(value))), nil
		case "(I)V":
			return strconv.FormatInt(int64(int32(value)), 10), nil
		case "(J)V":
			high, highErr := r.parameter(3)
			if highErr != nil {
				return "", highErr
			}
			return strconv.FormatInt(
				int64(uint64(high)<<32|uint64(value)),
				10,
			), nil
		default:
			return "", fmt.Errorf(
				"unsupported KTF PrintStream value descriptor %s",
				descriptor,
			)
		}
	}
	switch name + descriptor {
	case "<init>(Ljava/io/OutputStream;)V":
		redirected, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if redirected == 0 {
			return 0, r.raiseHostJavaException(
				"java/lang/NullPointerException",
			)
		}
		r.outputTargets[instance] = redirected
		delete(r.printStreamErrors, instance)
		return 0, nil
	case "print(Ljava/lang/Object;)V", "print(Ljava/lang/String;)V",
		"print([C)V", "print(Z)V", "print(C)V", "print(I)V",
		"print(J)V",
		"println(Ljava/lang/Object;)V", "println(Ljava/lang/String;)V",
		"println([C)V", "println(Z)V", "println(C)V", "println(I)V",
		"println(J)V":
		value, valueErr := printValue()
		if valueErr != nil {
			return 0, valueErr
		}
		if name == "println" {
			value += "\n"
		}
		appendText(value)
		return 0, nil
	case "println()V":
		appendText("\n")
		return 0, nil
	case "write(I)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		appendBytes([]byte{byte(value)})
		return 0, nil
	case "write([BII)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if array == 0 {
			return 0, r.raiseHostJavaException(
				"java/lang/NullPointerException",
			)
		}
		offset, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		count, valueErr := r.parameter(4)
		if valueErr != nil {
			return 0, valueErr
		}
		data, valueErr := r.readJavaByteArrayRange(array, offset, count)
		if valueErr != nil {
			return 0, valueErr
		}
		appendBytes(data)
		return 0, nil
	case "checkError()Z":
		return boolWord(r.printStreamErrors[instance]), nil
	case "setError()V":
		r.printStreamErrors[instance] = true
		return 0, nil
	case "flush()V", "close()V":
		return 0, nil
	default:
		r.recordUnimplementedJava("java/io/PrintStream", name, descriptor)
		return 0, nil
	}
}

func encodeKTFModifiedUTF8(value string) []byte {
	encoded := make([]byte, 0, len(value)*2)
	for _, codeUnit := range utf16.Encode([]rune(value)) {
		switch {
		case codeUnit != 0 && codeUnit < 0x80:
			encoded = append(encoded, byte(codeUnit))
		case codeUnit < 0x800:
			encoded = append(
				encoded,
				0xc0|byte(codeUnit>>6),
				0x80|byte(codeUnit&0x3f),
			)
		default:
			encoded = append(
				encoded,
				0xe0|byte(codeUnit>>12),
				0x80|byte(codeUnit>>6&0x3f),
				0x80|byte(codeUnit&0x3f),
			)
		}
	}
	return encoded
}

func (r *Runtime) inputReaderSource(instance uint32) uint32 {
	source := r.inputTargets[instance]
	for depth := 0; source != 0 && depth < 64; depth++ {
		redirected := r.inputTargets[source]
		if redirected == 0 || redirected == source {
			break
		}
		source = redirected
	}
	return source
}

func ktfJavaTextEncodingWord(encoding shared.TextEncoding) uint32 {
	switch encoding {
	case shared.EncodingUTF8:
		return 1
	case shared.EncodingUTF16LE:
		return 2
	case shared.EncodingUTF16BE:
		return 3
	default:
		return 4
	}
}

func ktfJavaTextEncodingFromWord(value uint32) shared.TextEncoding {
	switch value {
	case 1:
		return shared.EncodingUTF8
	case 2:
		return shared.EncodingUTF16LE
	case 3:
		return shared.EncodingUTF16BE
	default:
		return shared.EncodingEUCKR
	}
}

func (r *Runtime) readInputStreamReaderChars(
	instance, array, offset, count uint32,
) (uint32, error) {
	length, err := r.javaArrayLength(array)
	if err != nil {
		return 0, err
	}
	if offset > length || count > length-offset {
		return 0, r.raiseHostJavaException("java/lang/IndexOutOfBoundsException")
	}
	if count == 0 {
		return 0, nil
	}
	stream := r.inputStreams[r.inputReaderSource(instance)]
	if stream == nil {
		return ^uint32(0), nil
	}
	characters, next, err := r.decodeInputStreamReaderChars(instance, stream, count)
	if err != nil {
		return 0, err
	}
	if len(characters) == 0 {
		return ^uint32(0), nil
	}
	fields, err := r.ReadU32(array)
	if err != nil {
		return 0, err
	}
	encoded := make([]byte, len(characters)*2)
	for index, character := range characters {
		binary.LittleEndian.PutUint16(
			encoded[index*2:],
			character,
		)
	}
	if err := r.CPU.WriteMemory(fields+8+offset*2, encoded); err != nil {
		return 0, err
	}
	stream.position = next
	return uint32(len(characters)), nil
}

func (r *Runtime) decodeInputStreamReaderChars(
	instance uint32,
	stream *ktfInputStream,
	count uint32,
) ([]uint16, uint32, error) {
	if stream == nil {
		return nil, 0, nil
	}
	if count == 0 {
		return nil, stream.position, nil
	}
	encodingWord, fieldErr := r.readJavaFieldWord(instance, 0)
	tracked := fieldErr == nil
	encoding := ktfJavaTextEncodingFromWord(encodingWord)
	pending := uint32(0)
	if tracked {
		pending, fieldErr = r.readJavaFieldWord(instance, 4)
		if fieldErr != nil {
			return nil, stream.position, fieldErr
		}
	}
	remaining := uint32(len(stream.data)) - stream.position
	characters := make([]uint16, 0, min(count, remaining+1))
	position := stream.position
	if pending != 0 {
		characters = append(characters, uint16(pending))
		pending = 0
	}
	if len(characters) == 0 && stream.position >= uint32(len(stream.data)) {
		return nil, stream.position, nil
	}
	for uint32(len(characters)) < count && position < uint32(len(stream.data)) {
		switch encoding {
		case shared.EncodingUTF16LE, shared.EncodingUTF16BE:
			if uint32(len(stream.data))-position < 2 {
				return nil, stream.position, fmt.Errorf("KTF Java InputStreamReader has truncated UTF-16 input")
			}
			var codeUnit uint16
			if encoding == shared.EncodingUTF16LE {
				codeUnit = binary.LittleEndian.Uint16(stream.data[position:])
			} else {
				codeUnit = binary.BigEndian.Uint16(stream.data[position:])
			}
			characters = append(characters, codeUnit)
			position += 2
		case shared.EncodingUTF8:
			character, encodedSize := utf8.DecodeRune(stream.data[position:])
			if character == utf8.RuneError && encodedSize == 1 &&
				stream.data[position] >= utf8.RuneSelf {
				return nil, stream.position, fmt.Errorf("KTF Java InputStreamReader has malformed UTF-8 input")
			}
			units := utf16.Encode([]rune{character})
			characters = append(characters, units[0])
			if len(units) == 2 {
				if uint32(len(characters)) < count {
					characters = append(characters, units[1])
				} else {
					pending = uint32(units[1])
				}
			}
			position += uint32(encodedSize)
		default:
			encodedSize := uint32(1)
			if stream.data[position]&0x80 != 0 {
				encodedSize = 2
			}
			if encodedSize > uint32(len(stream.data))-position {
				return nil, stream.position, fmt.Errorf("KTF Java InputStreamReader has truncated EUC-KR input")
			}
			value, err := r.Services.Text.Decode(
				stream.data[position:position+encodedSize],
				shared.EncodingEUCKR,
			)
			if err != nil {
				return nil, stream.position, err
			}
			decoded := []rune(value)
			if len(decoded) != 1 || decoded[0] > math.MaxUint16 {
				return nil, stream.position, fmt.Errorf("KTF Java InputStreamReader decoded an invalid character")
			}
			characters = append(characters, uint16(decoded[0]))
			position += encodedSize
		}
	}
	if tracked {
		if err := r.WriteJavaFieldWord(instance, 4, pending); err != nil {
			return nil, stream.position, err
		}
	}
	return characters, position, nil
}

func (r *Runtime) handleByteArrayOutputStreamMethod(
	name, descriptor string,
) (uint32, error) {
	instance, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	switch name + descriptor {
	case "<init>()V", "<init>(I)V":
		r.outputStreams[instance] = nil
		return 0, nil
	case "write(I)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		r.outputStreams[instance] = append(
			r.outputStreams[instance],
			byte(value),
		)
		return 0, nil
	case "write([B)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		data, valueErr := r.readJavaByteArray(array)
		if valueErr != nil {
			return 0, valueErr
		}
		r.outputStreams[instance] = append(r.outputStreams[instance], data...)
		return 0, nil
	case "write([BII)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		offset, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		count, valueErr := r.parameter(4)
		if valueErr != nil {
			return 0, valueErr
		}
		data, valueErr := r.readJavaByteArrayRange(array, offset, count)
		if valueErr != nil {
			return 0, valueErr
		}
		r.outputStreams[instance] = append(r.outputStreams[instance], data...)
		return 0, nil
	case "toByteArray()[B":
		return r.newJavaByteArray(r.outputStreams[instance])
	case "size()I":
		return uint32(len(r.outputStreams[instance])), nil
	case "reset()V":
		r.outputStreams[instance] = nil
		return 0, nil
	case "toString()Ljava/lang/String;":
		value, valueErr := r.Services.Text.Decode(
			r.outputStreams[instance],
			shared.EncodingEUCKR,
		)
		if valueErr != nil {
			return 0, valueErr
		}
		return r.NewJavaString(value)
	case "close()V":
		return 0, nil
	default:
		return 0, nil
	}
}

func (r *Runtime) handleOutputStreamMethod(
	name, descriptor string,
) (uint32, error) {
	instance, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	target := r.outputStreamTarget(instance)
	appendBytes := func(data []byte) error {
		return r.appendOutputBytes(target, data)
	}
	switch name + descriptor {
	case "<init>()V":
		r.outputStreams[instance] = nil
		return 0, nil
	case "<init>(Ljava/io/OutputStream;)V":
		redirected, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if redirected == 0 {
			redirected = instance
		}
		r.outputTargets[instance] = redirected
		return 0, nil
	case "write(I)V", "writeByte(I)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		return 0, appendBytes([]byte{byte(value)})
	case "writeBoolean(Z)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		if value != 0 {
			value = 1
		}
		return 0, appendBytes([]byte{byte(value)})
	case "writeShort(I)V", "writeChar(I)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		var encoded [2]byte
		binary.BigEndian.PutUint16(encoded[:], uint16(value))
		return 0, appendBytes(encoded[:])
	case "writeInt(I)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		var encoded [4]byte
		binary.BigEndian.PutUint32(encoded[:], value)
		return 0, appendBytes(encoded[:])
	case "writeLong(J)V", "writeDouble(D)V":
		low, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		high, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		var encoded [8]byte
		binary.BigEndian.PutUint64(encoded[:], uint64(high)<<32|uint64(low))
		return 0, appendBytes(encoded[:])
	case "writeFloat(F)V":
		value, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		var encoded [4]byte
		binary.BigEndian.PutUint32(encoded[:], value)
		return 0, appendBytes(encoded[:])
	case "writeChars(Ljava/lang/String;)V":
		text, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		codeUnits := utf16.Encode([]rune(r.javaStringValue(text)))
		encoded := make([]byte, len(codeUnits)*2)
		for index, codeUnit := range codeUnits {
			binary.BigEndian.PutUint16(encoded[index*2:], codeUnit)
		}
		return 0, appendBytes(encoded)
	case "writeUTF(Ljava/lang/String;)V":
		text, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		encoded := encodeKTFModifiedUTF8(r.javaStringValue(text))
		if len(encoded) > 0xffff {
			return r.raiseJavaException(
				"java/io/UTFDataFormatException",
				0,
			)
		}
		var header [2]byte
		binary.BigEndian.PutUint16(header[:], uint16(len(encoded)))
		if writeErr := appendBytes(header[:]); writeErr != nil {
			return 0, writeErr
		}
		return 0, appendBytes(encoded)
	case "write([B)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		data, valueErr := r.readJavaByteArray(array)
		if valueErr != nil {
			return 0, valueErr
		}
		return 0, appendBytes(data)
	case "write([BII)V":
		array, valueErr := r.parameter(2)
		if valueErr != nil {
			return 0, valueErr
		}
		offset, valueErr := r.parameter(3)
		if valueErr != nil {
			return 0, valueErr
		}
		count, valueErr := r.parameter(4)
		if valueErr != nil {
			return 0, valueErr
		}
		data, valueErr := r.readJavaByteArrayRange(array, offset, count)
		if valueErr != nil {
			return 0, valueErr
		}
		return 0, appendBytes(data)
	case "close()V":
		return 0, r.closeLocalSocket(target)
	case "flush()V":
		if id, local := r.socketServices[target]; local && id == 0 {
			return 0, r.raiseHostJavaException("java/io/IOException")
		}
		return 0, nil
	default:
		return 0, nil
	}
}
