ount > 1 {
			x, _, _ := procGetSystemMetrics.Call(76) // SM_XVIRTUALSCREEN
			y, _, _ := procGetSystemMetrics.Call(77) // SM_YVIRTUALSCREEN
			w, _, _ := procGetSystemMetrics.Call(78) // SM_CXVIRTUALSCREEN
			h, _, _ := procGetSystemMetrics.Call(79) // SM_CYVIRTUALSCREEN
			info["virtual_screen"] = [4]int{int(x), int(y), int(x) + int(w), int(y) + int(h)}
		}
	}
	return info
}

// ---- clipboard --------------------------------------------------------------

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// ptrFromPinnedAddr reinterprets a memory address returned by the kernel
// (GlobalLock and friends) as a pointer. The memory is allocated outside Go's
// heap and pinned for the lifetime of the lock, so the conversion is safe;
// going through the uintptr variable bit-for-bit is the only way to express
// it that go vet accepts, because vet cannot know the memory is unmanaged.
func ptrFromPinnedAddr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

// openClipboardWithRetry opens the clipboard of the calling thread's desktop.
// The clipboard is a single shared resource: another application holding it
// open (even briefly, while copying) makes OpenClipboard fail, so short
// retry is the documented and only correct response. The caller must hold
// the OS thread locked and must close the clipboard on success.
func openClipboardWithRetry() error {
	deadline := time.Now().Add(600 * time.Millisecond)
	for {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return notSent("clipboard_busy",
				"another application is holding the clipboard open; retry shortly")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func clipboardSequenceNumber() uint32 {
	r, _, _ := procGetClipboardSequenceNum.Call()
	return uint32(r)
}

// clipboardFormatNames enumerates the formats currently on the clipboard.
// Well-known formats are reported by their constant names, registered formats
// (RTF, HTML, PNG, ...) by the name the owning application registered.
func clipboardFormatNames() []string {
	wellKnown := map[uint32]string{
		1: "CF_TEXT", 2: "CF_BITMAP", 3: "CF_METAFILEPICT", 4: "CF_SYLK",
		5: "CF_DIF", 6: "CF_TIFF", 7: "CF_OEMTEXT", 8: "CF_DIB",
		9: "CF_PALETTE", 10: "CF_PENDATA", 11: "CF_RIFF", 12: "CF_WAVE",
		13: "CF_UNICODETEXT", 14: "CF_ENHMETAFILE", 15: "CF_HDROP",
		16: "CF_LOCALE", 17: "CF_DIBV5",
	}
	var out []string
	format := uintptr(0)
	// The cap is defensive: a broken clipboard owner chain should not be
	// able to spin this loop forever.
	for i := 0; i < 256; i++ {
		r, _, _ := procEnumClipboardFormats.Call(format)
		if r == 0 {
			break
		}
		format = r
		id := uint32(r)
		if name, ok := wellKnown[id]; ok {
			out = append(out, name)
			continue
		}
		var buf [128]uint16
		n, _, _ := procGetClipboardFormatNameW.Call(r, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 {
			out = append(out, string(utf16.Decode(buf[:n])))
		} else {
			out = append(out, fmt.Sprintf("format_%d", id))
		}
	}
	return out
}

// platformClipboardRead reads the clipboard in one open/close cycle. The OS
// thread is locked because the open clipboard is associated with the calling
// thread: a goroutine migration between open and close would unbalance the
// clipboard for every other application on the desktop.
func platformClipboardRead() (clipboardData, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := openClipboardWithRetry(); err != nil {
		return clipboardData{}, err
	}
	defer procCloseClipboard.Call()

	data := clipboardData{
		Formats:  clipboardFormatNames(),
		Sequence: clipboardSequenceNumber(),
	}
	if r, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText); r == 0 {
		return data, nil
	}
	// Format availability is what the clipboard advertises; treat it as the
	// source of truth for has_text. Owners using delayed rendering only
	// produce the data when GetClipboardData asks for it, and a busy or
	// dying owner can fail that render, so a NULL handle is not the same as
	// "no text".
	data.HasText = true
	h, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if h == 0 {
		data.TextUnavailable = true
		return data, nil
	}
	size, _, _ := procGlobalSize.Call(h)
	if size == 0 {
		// A zero-length allocation is genuinely empty clipboard text, not a
		// render failure.
		return data, nil
	}
	if size > maxClipboardReadBytes {
		size = maxClipboardReadBytes
		data.ReadCapped = true
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return clipboardData{}, notSent("clipboard_failed", "could not lock the clipboard data handle")
	}
	units := unsafe.Slice((*uint16)(ptrFromPinnedAddr(p)), int(size)/2)
	end := len(units)
	for i, u := range units {
		if u == 0 {
			end = i
			break
		}
	}
	text := string(utf16.Decode(units[:end]))
	procGlobalUnlock.Call(h)
	data.HasText = true
	data.Text = text
	return data, nil
}

// platformClipboardWrite replaces the clipboard contents with Unicode text.
// Memory ownership follows the Win32 contract: the backing store is allocated
// with GlobalAlloc, and a successful SetClipboardData hands it to the system,
// so it is deliberately never freed on the success path.
func platformClipboardWrite(text string) (uint32, error) {
	units := utf16.Encode([]rune(text))
	byteLen := (len(units) + 1) * 2 // trailing NUL terminator

	h, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(byteLen))
	if h == 0 {
		return 0, notSent("clipboard_failed", "could not allocate memory for the clipboard text")
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		procGlobalFree.Call(h)
		return 0, notSent("clipboard_failed", "could not lock memory for the clipboard text")
	}
	dst := unsafe.Slice((*uint16)(ptrFromPinnedAddr(p)), len(units)+1)
	copy(dst, units)
	dst[len(units)] = 0
	procGlobalUnlock.Call(h)

	// From here the clipboard itself is involved. EmptyClipboard clearing
	// the previous contents is a real mutation, so a failure after it is
	// outcome unknown rather than not_sent.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := openClipboardWithRetry(); err != nil {
		procGlobalFree.Call(h)
		return 0, err
	}
	defer procCloseClipboard.Call()

	if r, _, errno := procEmptyClipboard.Call(); r == 0 {
		procGlobalFree.Call(h)
		return 0, notSent("clipboard_failed", "could not empty the clipboard: %v", errno)
	}
	if r, _, errno := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
		procGlobalFree.Call(h)
		return 0, &backendError{outcomeUnknown, "clipboard_failed",
			fmt.Sprintf("the clipboard was emptied but setting the new text failed: %v; the previous clipboard contents are gone", errno)}
	}
	return clipboardSequenceNumber(), nil
}
