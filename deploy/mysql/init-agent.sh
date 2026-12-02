# Sourced by the official MySQL entrypoint on first initialization.
hostkit_create_agent_account() {
    local password="${HOSTKIT_MYSQL_ADMIN_PASSWORD:-}"
    if [[ ! "$password" =~ ^[0-9a-f]{64}$ ]]; then
        mysql_error "HOSTKIT_MYSQL_ADMIN_PASSWORD must be 64 lowercase hex characters"
    fi
    local source="${HOSTKIT_MYSQL_AGENT_HOST:-172.31.250.2}"
    if [[ "$source" != 172.31.250.1 && "$source" != 172.31.250.2 ]]; then
        mysql_error "unsupported HostKit agent source address"
    fi
    docker_process_sql <<SQL
CREATE USER 'hostkit_agent'@'$source' IDENTIFIED BY '$password' REQUIRE SSL;
GRANT CREATE USER, PROCESS, CONNECTION_ADMIN ON *.* TO 'hostkit_agent'@'$source';
GRANT SELECT (User, Host, Db, Insert_priv, Update_priv, Create_priv, Alter_priv, References_priv, Index_priv, Create_tmp_table_priv, Lock_tables_priv, Create_view_priv, Show_view_priv, Create_routine_priv, Alter_routine_priv, Execute_priv, Event_priv, Trigger_priv) ON mysql.db TO 'hostkit_agent'@'$source';
GRANT SELECT (Db) ON mysql.tables_priv TO 'hostkit_agent'@'$source';
GRANT SELECT (Db) ON mysql.columns_priv TO 'hostkit_agent'@'$source';
GRANT SELECT (Db) ON mysql.procs_priv TO 'hostkit_agent'@'$source';
GRANT SELECT (User, Host, account_locked) ON mysql.user TO 'hostkit_agent'@'$source';
GRANT ALL PRIVILEGES ON \`t%\`.* TO 'hostkit_agent'@'$source' WITH GRANT OPTION;
SQL
}
hostkit_create_agent_account
