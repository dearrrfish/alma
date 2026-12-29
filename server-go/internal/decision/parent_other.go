//go:build !linux && !darwin

package decision

func DropParent() {}

// Remain disabled until the platform has private handle and ACL support.
func OpenParent(string, int) (*Service, func(), error) { return nil, func() {}, nil }
