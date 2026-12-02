# 在 Bash 中 source 此文件，连接信息可通过同名环境变量覆盖。
export OG_HOST="${OG_HOST:-127.0.0.1}"
export OG_PORT="${OG_PORT:-3308}"
export OG_USER="${OG_USER:-gotest}"
export OG_DB="${OG_DB:-gotest}"
if [[ -z "${OG_PASS:-}" ]]; then
    read -rsp '数据库密码: ' OG_PASS
    echo
fi
export OG_PASS
