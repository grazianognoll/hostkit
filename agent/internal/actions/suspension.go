package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

const suspensionPath = ".hostkit/suspension.json"

var containerIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type suspensionState struct {
	JobID            int64
	Blocked          bool
	Complete         bool
	DesiredSuspended bool
	UnlockUnix       bool
	UnixExpiry       string
	Containers       map[string]containerState
	PostgresRoles    map[string]bool
	MySQLUsers       map[string]bool // true if the account was unlocked before suspension
}

type containerState struct {
	Running bool
	Policy  string
}

type suspensionInput struct {
	AccountInput
	JobID     int64 `json:"job_id"`
	Suspended *bool `json:"suspended"`
	Domains   []struct {
		ID        int64  `json:"domain_id"`
		Name      string `json:"name"`
		Active    bool   `json:"active"`
		Mailboxes []struct {
			Address string `json:"address"`
			Active  bool   `json:"active"`
		} `json:"mailboxes"`
	} `json:"domains"`
}

func readSuspension(files *os.Root) (suspensionState, error) {
	state := suspensionState{Containers: map[string]containerState{}, MySQLUsers: map[string]bool{}}
	info, err := files.Lstat(".hostkit")
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil || !info.IsDir() || !trustedOwner(info) {
		return state, fmt.Errorf("invalid tenant state directory")
	}
	info, err = files.Lstat(suspensionPath)
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil || !info.Mode().IsRegular() || !trustedOwner(info) {
		return state, fmt.Errorf("invalid tenant suspension record")
	}
	data, err := files.ReadFile(suspensionPath)
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, err
	}
	if state.JobID <= 0 || state.Containers == nil || state.MySQLUsers == nil {
		return state, fmt.Errorf("invalid tenant suspension state")
	}
	return state, nil
}

func (e *Executor) writeSuspension(state suspensionState) error {
	body, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return atomicWrite(e.files, suspensionPath, body, 0600)
}

func (e *Executor) setSuspension(payload json.RawMessage, deleting bool) (output string, resultErr error) {
	var req suspensionInput
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	uid, err := req.uid()
	if err != nil {
		return "", err
	}
	if req.JobID <= 0 || req.Suspended == nil || (deleting && !*req.Suspended) {
		return "", fmt.Errorf("invalid suspension request")
	}
	for _, domain := range req.Domains {
		if domain.ID <= 0 {
			return "", fmt.Errorf("%w: missing suspension domain reservation", ErrScope)
		}
		if err := validateHostname(domain.Name); err != nil {
			return "", err
		}
		for _, box := range domain.Mailboxes {
			if !addressInDomain(box.Address, domain.Name, false) {
				return "", fmt.Errorf("mailbox does not belong to suspension domain")
			}
		}
	}
	if len(req.Domains) > 0 {
		if err := e.requireMailcow(); err != nil {
			return "", err
		}
	}
	state, err := readSuspension(e.files)
	if err != nil {
		return "", err
	}
	if state.JobID > req.JobID {
		return "", fmt.Errorf("tenant suspension job superseded")
	}
	if state.JobID == req.JobID {
		if state.DesiredSuspended != *req.Suspended {
			return "", fmt.Errorf("suspension job has conflicting intent")
		}
		if state.Complete {
			return "tenant service state already applied", nil
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	accountExists := true
	if deleting {
		home, err := e.trustedTenantPath(req.Tenant)
		if err != nil {
			return "", err
		}
		accountExists, err = e.account(ctx, req.AccountInput, home)
		if err != nil {
			return "", err
		}
	} else if err := e.requireAccount(ctx, req.AccountInput); err != nil {
		return "", err
	}
	if err := ensureClientDir(e.files); err != nil {
		return "", err
	}
	state.JobID, state.DesiredSuspended, state.Complete = req.JobID, *req.Suspended, false
	if !*req.Suspended && !state.Blocked {
		state.Complete = true
		return "tenant services already active", e.writeSuspension(state)
	}
	if *req.Suspended && accountExists && !state.Blocked && !containerMode() {
		raw, err := e.host.run(ctx, "", nil, nil, "getent", "--", "shadow", req.Tenant)
		if err != nil {
			return "", err
		}
		fields := strings.Split(strings.TrimSpace(string(raw)), ":")
		if len(fields) != 9 || fields[0] != req.Tenant || fields[1] == "" {
			return "", fmt.Errorf("invalid tenant shadow record")
		}
		state.UnlockUnix = !strings.HasPrefix(fields[1], "!")
		state.UnixExpiry = "-1"
		if fields[7] != "" && fields[7] != "-1" {
			days, err := strconv.ParseInt(fields[7], 10, 32)
			if err != nil || days < 0 || days > 2932896 {
				return "", fmt.Errorf("invalid tenant Unix expiration")
			}
			state.UnixExpiry = time.Unix(days*86400, 0).UTC().Format(time.DateOnly)
		}
	}
	if *req.Suspended {
		state.Blocked = true
	}
	if err := e.writeSuspension(state); err != nil {
		return "", err
	}
	ids, dockerErr := e.tenantContainers(ctx, req.Tenant)
	if *req.Suspended {
		var unixErr error
		if accountExists {
			unixErr = e.lockTenantUnix(ctx, req.Tenant, uid)
		}
		if dockerErr == nil {
			dockerErr = e.applyContainerSuspension(ctx, ids, true, &state)
		}
		err := errors.Join(unixErr, dockerErr, e.applyMySQLSuspension(ctx, req.Tenant, true, &state), e.applyPostgresSuspension(ctx, req.Tenant, true, &state), e.applyMailSuspension(ctx, req, true))
		if err != nil {
			return "", err
		}
		state.Complete = true
		return "tenant services suspended", e.writeSuspension(state)
	}
	if dockerErr != nil {
		return "", dockerErr
	}

	// If restoration fails, reapply the block to services already restored.
	// Keep the original snapshots so a later request can retry restoration.
	defer func() {
		if resultErr == nil {
			return
		}
		rollback, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		resultErr = errors.Join(resultErr, e.writeSuspension(state), e.lockTenantUnix(rollback, req.Tenant, uid),
			e.applyContainerSuspension(rollback, ids, true, &state),
			e.applyMySQLSuspension(rollback, req.Tenant, true, &state), e.applyPostgresSuspension(rollback, req.Tenant, true, &state), e.applyMailSuspension(rollback, req, true))
	}()
	if err := e.applyMySQLSuspension(ctx, req.Tenant, false, &state); err != nil {
		return "", err
	}
	if err := e.applyPostgresSuspension(ctx, req.Tenant, false, &state); err != nil {
		return "", err
	}
	if err := e.applyMailSuspension(ctx, req, false); err != nil {
		return "", err
	}
	if containerMode() {
		if err := e.setContainerAccountSuspension(ctx, req.AccountInput, false); err != nil {
			return "", err
		}
	} else {
		args := []string{"--expiredate", state.UnixExpiry}
		if state.UnlockUnix {
			args = append(args, "--unlock")
		}
		if _, err := e.host.run(ctx, "", nil, nil, "usermod", append(args, "--", req.Tenant)...); err != nil {
			return "", err
		}
	}
	if err := e.applyContainerSuspension(ctx, ids, false, &state); err != nil {
		return "", err
	}
	return "tenant services restored", e.writeSuspension(suspensionState{
		JobID: req.JobID, Complete: true, Containers: map[string]containerState{}, MySQLUsers: map[string]bool{},
	})
}

func (e *Executor) tenantContainers(ctx context.Context, tenant string) ([]string, error) {
	home, err := e.trustedTenantPath(tenant)
	if err != nil {
		return nil, err
	}
	if err := e.checkComposeProject(ctx, tenant, home); err != nil {
		return nil, err
	}
	ids, err := e.listContainers(ctx, tenant, home, "--all", "--no-trunc", "-q")
	return strings.Fields(string(ids)), err
}

func (e *Executor) setContainerAccountSuspension(ctx context.Context, a AccountInput, suspended bool) error {
	return e.updateContainerAccount(ctx, a, false, false, func(account *sftpAccount) {
		account.Suspended = suspended
	})
}

func (e *Executor) lockTenantUnix(ctx context.Context, tenant, uid string) error {
	if containerMode() {
		id, err := strconv.ParseInt(uid, 10, 32)
		if err != nil {
			return err
		}
		return e.setContainerAccountSuspension(ctx, AccountInput{Tenant: tenant, UID: id}, true)
	}
	if _, err := e.host.run(ctx, "", nil, nil, "usermod", "--lock", "--expiredate", "1970-01-02", "--", tenant); err != nil {
		return err
	}
	_, err := e.host.run(ctx, "", nil, nil, "pkill", "-KILL", "-u", uid)
	if exited(err, 1) {
		return nil
	}
	return err
}

func (e *Executor) applyContainerSuspension(ctx context.Context, ids []string, suspend bool, state *suspensionState) error {
	for _, id := range ids {
		if !containerIDPattern.MatchString(id) {
			return fmt.Errorf("invalid Docker container ID")
		}
		prior, known := state.Containers[id]
		if suspend && !known {
			raw, err := e.host.run(ctx, "", nil, nil, "docker", "inspect", "--type", "container", "--format", "{{json .State.Running}} {{json .HostConfig.RestartPolicy}}", "--", id)
			if err != nil {
				return err
			}
			running, policy, ok := strings.Cut(strings.TrimSpace(string(raw)), " ")
			if !ok {
				return fmt.Errorf("invalid Docker container state")
			}
			var restart struct {
				Name              string
				MaximumRetryCount int
			}
			if err := json.Unmarshal([]byte(policy), &restart); err != nil {
				return err
			}
			prior.Running, err = strconv.ParseBool(running)
			if err != nil {
				return err
			}
			prior.Policy = restart.Name
			switch prior.Policy {
			case "no", "always", "unless-stopped":
			case "on-failure":
				if restart.MaximumRetryCount > 0 {
					prior.Policy += ":" + strconv.Itoa(restart.MaximumRetryCount)
				}
			default:
				return fmt.Errorf("unexpected Docker restart policy")
			}
			state.Containers[id] = prior
			if err := e.writeSuspension(*state); err != nil {
				return err
			}
		}
		if suspend {
			if _, err := e.host.run(ctx, "", nil, nil, "docker", "update", "--restart=no", "--", id); err != nil {
				return err
			}
			if _, err := e.host.run(ctx, "", nil, nil, "docker", "stop", "--", id); err != nil {
				return err
			}
		} else if known {
			if _, err := e.host.run(ctx, "", nil, nil, "docker", "update", "--restart="+prior.Policy, "--", id); err != nil {
				return err
			}
			if prior.Running {
				if _, err := e.host.run(ctx, "", nil, nil, "docker", "start", "--", id); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (e *Executor) applyMySQLSuspension(ctx context.Context, tenant string, suspend bool, state *suspensionState) error {
	if !suspend && len(state.MySQLUsers) == 0 {
		return nil
	}
	// Inventory every host for each tenant account, including legacy wildcard grants.
	prefix := tenant + "_"
	predicate := fmt.Sprintf("LEFT(BINARY User, %d) = '%s'", len(prefix), prefix)
	users, err := e.mysqlExecContext(ctx, "SELECT User, Host, account_locked FROM mysql.user WHERE "+predicate+";")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(users), "\n") {
		if line == "" {
			continue
		}
		columns := strings.Split(line, "\t")
		if len(columns) != 3 {
			return fmt.Errorf("unexpected MySQL account in tenant inventory")
		}
		username, host, locked := columns[0], columns[1], columns[2]
		account, err := mysqlAccountAtHost(username, host)
		if err != nil || !strings.HasPrefix(username, prefix) || len(username) == len(prefix) || (locked != "Y" && locked != "N") {
			return fmt.Errorf("unexpected MySQL account in tenant inventory")
		}
		key := username + "@" + host
		wasUnlocked, known := state.MySQLUsers[key]
		if !known && host == "%" {
			// Older suspension snapshots used the bare username for wildcard accounts.
			wasUnlocked, known = state.MySQLUsers[username]
		}
		if suspend {
			if !known {
				state.MySQLUsers[key] = locked == "N"
				if err := e.writeSuspension(*state); err != nil {
					return err
				}
			}
			if _, err := e.mysqlExecContext(ctx, "ALTER USER "+account+" ACCOUNT LOCK;"); err != nil {
				return err
			}
		} else if wasUnlocked {
			if _, err := e.mysqlExecContext(ctx, "ALTER USER "+account+" ACCOUNT UNLOCK;"); err != nil {
				return err
			}
		}
	}
	if !suspend {
		return nil
	}
	return e.killMySQLSessions(ctx, fmt.Sprintf("LEFT(BINARY USER, %d) = '%s'", len(prefix), prefix))
}

func (e *Executor) killMySQLSessions(ctx context.Context, predicate string) error {
	sessions, err := e.mysqlExecContext(ctx, "SELECT ID FROM information_schema.PROCESSLIST WHERE "+predicate+";")
	if err != nil {
		return err
	}
	for _, value := range strings.Fields(sessions) {
		id, err := strconv.ParseUint(value, 10, 64)
		if err != nil || id == 0 {
			return fmt.Errorf("invalid MySQL session ID")
		}
		sql := fmt.Sprintf("KILL CONNECTION %d;", id)
		if _, err := e.mysqlExecContext(ctx, sql); err != nil {
			// A session can close between the query and KILL.
			current, lookupErr := e.mysqlExecContext(ctx, fmt.Sprintf("SELECT ID FROM information_schema.PROCESSLIST WHERE ID = %d;", id))
			if lookupErr != nil || strings.TrimSpace(current) != "" {
				return err
			}
		}
	}
	return nil
}

func (e *Executor) applyMailSuspension(ctx context.Context, req suspensionInput, suspend bool) error {
	ctx = context.WithValue(ctx, dmsTenantKey{}, req.Tenant)
	active := func(configured bool) int {
		if !suspend && configured {
			return 1
		}
		return 0
	}
	for _, domain := range req.Domains {
		if _, err := e.ownedMailDomain(ctx, req.Tenant, domain.Name, domain.ID, false); err != nil {
			return err
		}
	}
	for _, domain := range req.Domains {
		if err := e.mailcow.EditDomain(ctx, mailcow.EditDomainRequest{Items: []string{domain.Name}, Attr: map[string]any{"active": active(domain.Active)}}); err != nil {
			return err
		}
		for _, box := range domain.Mailboxes {
			if err := e.mailcow.EditMailbox(ctx, mailcow.EditMailboxRequest{Items: []string{box.Address}, Attr: map[string]any{"active": active(box.Active)}}); err != nil {
				return err
			}
		}
	}
	return nil
}
