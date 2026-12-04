//go:build !unix

package rpc

// fileStatOwner windows has no unix owner semantics, always -1 (UI shows "—")
func fileStatOwner(string) (int, int) { return -1, -1 }
