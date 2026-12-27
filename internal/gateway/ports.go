package gateway

import (
	"fmt"
	"strconv"
	"strings"
)

// Ports is the range of ports that endpoints may use.
type Ports struct{ Low, High int }

// Contain reports whether port is in the range.
func (p Ports) Contain(port int) bool { return port >= p.Low && port <= p.High }

func (p Ports) String() string { return fmt.Sprintf("%d-%d", p.Low, p.High) }

// ParsePorts reads "low-high". Ports below 1024 are refused.
func ParsePorts(text string) (Ports, error) {
	low, high, _ := strings.Cut(text, "-")
	from, err1 := strconv.ParseUint(low, 10, 16)
	to, err2 := strconv.ParseUint(high, 10, 16)
	if err1 != nil || err2 != nil || from < 1024 || from > to {
		return Ports{}, fmt.Errorf("%q is not a range of ports such as 6432-6441", text)
	}
	return Ports{int(from), int(to)}, nil
}
