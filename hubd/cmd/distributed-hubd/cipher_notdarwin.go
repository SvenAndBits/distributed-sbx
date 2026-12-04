//go:build !darwin

package main

import "github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"

// resolveCipher off darwin is exactly the DEK-file path: something outside the
// hub — systemd, through the TPM — has already unsealed a plaintext DEK into a
// file, and the hub only reads it. The data directory is not needed here.
func resolveCipher(dekFile, _ string) (*crypt.Cipher, error) {
	return loadCipher(dekFile)
}
