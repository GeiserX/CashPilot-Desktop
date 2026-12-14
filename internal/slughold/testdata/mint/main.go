// Package main is the app side of TestMintForTestPanicsOutsideATest: a
// program that is not a test binary and asks for a test token.
package main

import "github.com/GeiserX/CashPilot-Desktop/internal/slughold"

func main() {
	_ = slughold.MintForTest("honeygain")
}
