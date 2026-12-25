package mcp

import (
	"context"
	"fmt"

	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"google.golang.org/protobuf/proto"
)

type serverRecord struct {
	info       *mcpv1.Server
	generation string
}

func findServers(ctx context.Context, db *sqlite.DB) ([]serverRecord, error) {
	rows, err := db.Read.QueryContext(ctx, "SELECT id, config, is_credential_set, config_generation FROM mcp_servers ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("读取 MCP 服务: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var servers []serverRecord
	for rows.Next() {
		s := &mcpv1.Server{Config: &mcpv1.ServerConfig{}}
		var raw []byte
		var generation string
		if err := rows.Scan(&s.Id, &raw, &s.HasCredentials, &generation); err != nil {
			return nil, fmt.Errorf("读取 MCP 配置: %w", err)
		}
		if err := proto.Unmarshal(raw, s.Config); err != nil {
			return nil, fmt.Errorf("解码 MCP 配置: %w", err)
		}
		servers = append(servers, serverRecord{info: s, generation: generation})
	}
	return servers, rows.Err()
}

func insertServer(ctx context.Context, db *sqlite.DB, rec serverRecord) error {
	// 仅编码非敏感配置，凭据只交给密钥服务。
	data, err := proto.Marshal(rec.info.GetConfig())
	if err != nil {
		return fmt.Errorf("编码 MCP 配置: %w", err)
	}
	_, err = db.Write.ExecContext(ctx, "INSERT INTO mcp_servers (id,config,is_credential_set,config_generation) VALUES(?,?,?,?)", rec.info.Id, data, rec.info.HasCredentials, rec.generation)
	return err
}

func updateServer(ctx context.Context, db *sqlite.DB, rec serverRecord) error {
	data, err := proto.Marshal(rec.info.GetConfig())
	if err != nil {
		return fmt.Errorf("编码 MCP 配置: %w", err)
	}
	_, err = db.Write.ExecContext(ctx, "UPDATE mcp_servers SET config=?,is_credential_set=?,config_generation=? WHERE id=?", data, rec.info.HasCredentials, rec.generation, rec.info.Id)
	return err
}

func deleteServer(ctx context.Context, db *sqlite.DB, rec serverRecord) error {
	_, err := db.Write.ExecContext(ctx, "DELETE FROM mcp_servers WHERE id=?", rec.info.Id)
	return err
}
