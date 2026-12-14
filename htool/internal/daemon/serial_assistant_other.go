//go:build !linux

package daemon

type assistantSession struct{}

func (m *hardwareManager) serialOperation(string, *serialRequest) hardwareReply {
	return hardwareError(503, "串口助手需要 Linux 板载串口。")
}
