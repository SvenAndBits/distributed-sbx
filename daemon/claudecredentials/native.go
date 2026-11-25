package claudecredentials

// OSStatus values are stable public Security.framework constants. Keep mapping
// portable so Linux tests can verify the safe error contract without native calls.
func nativeError(status int, locked bool) error {
	kind := Unavailable
	switch {
	case locked:
		kind = Locked
	case status == -25300: // errSecItemNotFound
		kind = Missing
	case status == -25299: // errSecDuplicateItem
		kind = Conflict
	case status == -25302: // errSecDataTooLarge: reject oversized native documents
		kind = Malformed
	case status == -25308 || status == -25315 || status == -25293 || status == -128: // interaction not allowed/required, auth failed, user canceled
		kind = Denied
	}
	return &Error{Kind: kind, Status: status}
}
