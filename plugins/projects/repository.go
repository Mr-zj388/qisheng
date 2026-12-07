package projects

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

type projectReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func createProject(ctx context.Context, db *sqlite.DB, key string, project *projectsv1.Project) (*projectsv1.Project, bool, error) {
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("开始登记项目: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	existing := &projectsv1.Project{}
	err = tx.QueryRowContext(ctx, "SELECT id, name, directory FROM projects WHERE directory_key = ? AND removed_at IS NULL", key).
		Scan(&existing.Id, &existing.Name, &existing.Directory)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, fmt.Errorf("查找已登记的项目: %w", err)
	}
	// 新项目排到最前面；查重和登记共用写连接上的同一个事务。
	_, err = tx.ExecContext(ctx, `INSERT INTO projects (id, name, directory, directory_key, sort_order)
		VALUES (?, ?, ?, ?, (SELECT COALESCE(MIN(sort_order), 1) - 1 FROM projects WHERE removed_at IS NULL))`,
		project.GetId(), project.GetName(), project.GetDirectory(), key)
	if err != nil {
		return nil, false, fmt.Errorf("登记项目: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("提交项目登记: %w", err)
	}
	return project, true, nil
}

func listProjects(ctx context.Context, db projectReader) ([]*projectsv1.Project, error) {
	rows, err := db.QueryContext(ctx, "SELECT id, name, directory FROM projects WHERE removed_at IS NULL ORDER BY sort_order, id")
	if err != nil {
		return nil, fmt.Errorf("查询项目列表: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var projects []*projectsv1.Project
	for rows.Next() {
		project := &projectsv1.Project{}
		if err := rows.Scan(&project.Id, &project.Name, &project.Directory); err != nil {
			return nil, fmt.Errorf("读取项目列表: %w", err)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历项目列表: %w", err)
	}
	return projects, nil
}

func getProject(ctx context.Context, db *sqlite.DB, id string) (*projectsv1.Project, error) {
	row := db.Read.QueryRowContext(ctx, "SELECT id, name, directory FROM projects WHERE id = ? AND removed_at IS NULL", id)
	return readProject(row)
}

func renameProject(ctx context.Context, db *sqlite.DB, id, name string) (*projectsv1.Project, error) {
	row := db.Write.QueryRowContext(ctx, "UPDATE projects SET name = ? WHERE id = ? AND removed_at IS NULL RETURNING id, name, directory", name, id)
	return readProject(row)
}

func readProject(row *sql.Row) (*projectsv1.Project, error) {
	project := &projectsv1.Project{}
	if err := row.Scan(&project.Id, &project.Name, &project.Directory); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errProjectNotFound
		}
		return nil, fmt.Errorf("读取项目: %w", err)
	}
	return project, nil
}

func moveProject(ctx context.Context, db *sqlite.DB, id, before string) error {
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始调整项目顺序: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	projects, err := listProjects(ctx, tx)
	if err != nil {
		return err
	}
	source := slices.IndexFunc(projects, func(p *projectsv1.Project) bool { return p.GetId() == id })
	if source == -1 {
		return errProjectNotFound
	}
	if id == before {
		return nil
	}
	project := projects[source]
	projects = slices.Delete(projects, source, source+1)
	target := len(projects)
	if before != "" {
		target = slices.IndexFunc(projects, func(p *projectsv1.Project) bool { return p.GetId() == before })
		if target == -1 {
			return errProjectNotFound
		}
	}
	for position, item := range slices.Insert(projects, target, project) {
		if _, err := tx.ExecContext(ctx, "UPDATE projects SET sort_order = ? WHERE id = ?", position, item.GetId()); err != nil {
			return fmt.Errorf("保存项目顺序: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交项目顺序: %w", err)
	}
	return nil
}

func removeProject(ctx context.Context, db *sqlite.DB, id, removedAt string) error {
	result, err := db.Write.ExecContext(ctx, "UPDATE projects SET removed_at = COALESCE(removed_at, ?) WHERE id = ?", removedAt, id)
	if err != nil {
		return fmt.Errorf("移除项目: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("取得项目移除结果: %w", err)
	}
	if count == 0 {
		return errProjectNotFound
	}
	return nil
}
