package api

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
)

var runtimeStateColumns = strings.Fields("be_id be_name srv_id srv_name srv_addr srv_op_state srv_admin_state " +
	"srv_uweight srv_iweight srv_time_since_last_change srv_check_status srv_check_result " +
	"srv_check_health srv_check_state srv_agent_state bk_f_forced_id srv_f_forced_id srv_fqdn " +
	"srv_port srvrecord srv_use_ssl srv_check_port srv_check_addr srv_agent_addr srv_agent_port")

// parseRuntimeServerState validates the whole version-1 table before reporting
// presence or absence. Reply completion is checked separately by the transport.
func parseRuntimeServerState(result, backendName, serverName string) (*models.RuntimeServer, error) {
	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) < 2 || lines[0] != "1" || !strings.HasPrefix(lines[1], "# ") {
		return nil, errors.New("invalid runtime server-state version or header")
	}
	columns := strings.Fields(strings.TrimPrefix(lines[1], "# "))
	if len(columns) < len(runtimeStateColumns) {
		return nil, errors.New("incomplete runtime server-state header")
	}
	for i, column := range runtimeStateColumns {
		if columns[i] != column {
			return nil, fmt.Errorf("unexpected runtime server-state column %q", columns[i])
		}
	}

	var found *models.RuntimeServer
	for _, line := range lines[2:] {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != len(columns) {
			return nil, fmt.Errorf("incomplete runtime server-state row %q", line)
		}
		backendID, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || backendID < 0 || (backendName != "" && fields[1] != backendName) {
			return nil, fmt.Errorf("invalid runtime server-state backend %q", line)
		}
		if _, err := strconv.ParseUint(fields[2], 10, 64); err != nil {
			return nil, fmt.Errorf("invalid runtime server id %q", fields[2])
		}
		adminMask, err := strconv.ParseUint(fields[6], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid runtime administrative state %q", fields[6])
		}
		port, err := strconv.ParseInt(fields[18], 10, 64)
		if err != nil || port < 0 || port > 65535 {
			return nil, fmt.Errorf("invalid runtime server port %q", fields[18])
		}
		var operational string
		switch fields[5] {
		case "0":
			operational = "down"
		case "1", "2":
			operational = "up"
		case "3":
			operational = "stopping"
		default:
			return nil, fmt.Errorf("invalid runtime operational state %q", fields[5])
		}
		admin := "ready"
		// FMAINT, IMAINT and RMAINT are effective maintenance. CMAINT (4)
		// only records the startup configuration and remains set after enable;
		// HMAINT (64) records a runtime FQDN change, not traffic eligibility.
		if adminMask&(0x01|0x02|0x20) != 0 {
			admin = "maint"
		} else if adminMask&(0x08|0x10) != 0 {
			admin = "drain"
		}
		if fields[3] == serverName {
			if found != nil {
				return nil, fmt.Errorf("duplicate runtime server %q", serverName)
			}
			found = &models.RuntimeServer{
				BackendID: &backendID, BackendName: fields[1], ID: fields[2],
				Name: fields[3], Address: fields[4], Port: &port,
				AdminState: admin, OperationalState: operational,
			}
		}
	}
	return found, nil //nolint:nilnil // A complete, valid table can establish absence.
}

func (c *clientNative) BackendServerRuntimeGet(backendName, serverName string) (*models.RuntimeServer, error) {
	if _, err := runtimeServerTarget(backendName, serverName); err != nil {
		return nil, err
	}
	result, err := c.executeServerCommand("show servers state " + backendName)
	if runtimeTargetAbsent(err) {
		return nil, nil //nolint:nilnil // The complete CLI reply confirms the backend is absent.
	}
	if err != nil {
		return nil, err
	}
	return parseRuntimeServerState(result, backendName, serverName)
}
