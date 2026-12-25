import type {
  Server,
  CreateServerRequestJson,
  UpdateServerRequestJson,
} from "@qisheng/proto/mcp/v1/mcp_pb";
import { useMutation } from "@tanstack/react-query";
import { Alert, Button, Flex, Form, Input, Modal, Radio } from "antd";
import * as api from "./mcp.api";

type Pair = { name: string; value: string };
type Fields = {
  name: string;
  transport: "http" | "stdio";
  url: string;
  command: string;
  args?: string;
  cwd?: string;
  env?: Pair[];
  secretEnv?: Pair[];
  token?: string;
  headers?: Pair[];
  auth: "keep" | "replace" | "clear";
};

function asMap(pairs: Pair[] = []) {
  const result = Object.fromEntries(
    pairs.map((pair) => [pair.name.trim(), pair.value]),
  );
  if (Object.keys(result).length !== pairs.length)
    throw new Error("请移除重复的名称");
  return result;
}

function Pairs({
  name,
  label,
}: {
  name: "headers" | "env" | "secretEnv";
  label: string;
}) {
  return (
    <Form.List name={name}>
      {(fields, { add, remove }) => (
        <Flex vertical gap="small">
          {fields.map((field) => (
            <Flex key={field.key} gap="small" align="start">
              <Form.Item
                name={[field.name, "name"]}
                rules={[
                  { required: true, whitespace: true, message: "请填写名称" },
                ]}
              >
                <Input aria-label={label + "名"} placeholder={label + "名"} />
              </Form.Item>
              <Form.Item
                name={[field.name, "value"]}
                rules={[{ required: true, message: "请填写值" }]}
              >
                <Input
                  aria-label={label + "值"}
                  type={name === "env" ? "text" : "password"}
                  autoComplete="off"
                  placeholder="值"
                />
              </Form.Item>
              <Button onClick={() => remove(field.name)}>移除</Button>
            </Flex>
          ))}
          <Flex>
            <Button type="dashed" onClick={() => add()}>
              添加{label}
            </Button>
          </Flex>
        </Flex>
      )}
    </Form.List>
  );
}

export function ServerEditor({
  server,
  onClose,
  onSaved,
}: {
  server?: Server;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [form] = Form.useForm<Fields>();
  const config = server?.config;
  const local = Form.useWatch("transport", form) === "stdio";
  const auth = Form.useWatch("auth", form);
  const url = Form.useWatch("url", form);
  const createOrUpdateServer = useMutation({
    gcTime: 0,
    mutationFn: async () => {
      const values = form.getFieldsValue();
      const shared = { name: values.name, enabled: config?.enabled ?? true };
      const request: CreateServerRequestJson | UpdateServerRequestJson = {
        config: local
          ? {
              ...shared,
              command: values.command,
              cwd: values.cwd,
              args: values.args?.split(/\r?\n/).filter(Boolean),
              env: asMap(values.env),
            }
          : { ...shared, url: values.url },
      };
      if (values.auth !== "replace" && !local && values.url.includes("?"))
        throw new Error("地址中的查询串会作为凭据保存，请选择替换凭据");
      if (values.auth === "clear") request.credentials = {};
      if (values.auth === "replace") {
        request.credentials = local
          ? { secretEnv: asMap(values.secretEnv) }
          : { token: values.token, headers: asMap(values.headers) };
      }
      if (server) await api.updateServer(server.id, request);
      else await api.createServer(request);
    },
    onSuccess: onSaved,
  });
  return (
    <Modal
      open
      // 默认挂到 body 时滚动锁会注入无 nonce 的样式。
      getContainer={false}
      title={server ? "编辑 MCP 服务" : "添加 MCP 服务"}
      onCancel={onClose}
      footer={null}
      closable={!createOrUpdateServer.isPending}
      maskClosable={false}
      keyboard={!createOrUpdateServer.isPending}
    >
      <Form<Fields>
        name="mcp-server"
        layout="vertical"
        form={form}
        disabled={createOrUpdateServer.isPending}
        initialValues={{
          name: config?.name,
          transport: config?.command ? "stdio" : "http",
          command: config?.command,
          args: config?.args.join("\n"),
          cwd: config?.cwd,
          url: config?.url,
          env: Object.entries(config?.env ?? {}).map(([name, value]) => ({
            name,
            value,
          })),
          auth: server?.hasCredentials ? "keep" : "replace",
        }}
        onFinish={() => createOrUpdateServer.mutate()}
      >
        <Form.Item
          name="name"
          label="服务名称"
          rules={[
            { required: true, whitespace: true, message: "请填写服务名称" },
          ]}
        >
          <Input autoFocus />
        </Form.Item>
        <Form.Item name="transport" label="传输方式">
          <Radio.Group
            options={[
              { value: "http", label: "远程 Streamable HTTP" },
              { value: "stdio", label: "本机 stdio" },
            ]}
          />
        </Form.Item>
        {local ? (
          <>
            <Form.Item
              label="启动命令"
              name="command"
              rules={[{ required: true, message: "请填写可执行程序" }]}
              extra="只运行你信任的程序。"
            >
              <Input placeholder="可执行程序名称或路径" />
            </Form.Item>
            <Form.Item
              label="启动参数"
              name="args"
              extra="每行一个参数。密钥请放入敏感环境变量。"
            >
              <Input.TextArea rows={2} />
            </Form.Item>
            <Form.Item label="工作目录" name="cwd">
              <Input placeholder="可选" />
            </Form.Item>
            <Form.Item>
              <Pairs name="env" label="普通环境变量" />
            </Form.Item>
          </>
        ) : (
          <Form.Item
            label="服务地址"
            name="url"
            rules={[{ required: true, message: "请填写服务地址" }]}
            extra="查询串随凭据加密保存，编辑时不显示。"
          >
            <Input
              aria-label="服务地址"
              type={url?.includes("?") ? "password" : "text"}
              autoComplete="off"
              placeholder="https://example.com/mcp"
            />
          </Form.Item>
        )}
        <Form.Item
          name="auth"
          label="已保存的凭据"
          hidden={!server?.hasCredentials}
        >
          <Radio.Group
            options={[
              { label: "保留凭据", value: "keep" },
              { label: "替换凭据", value: "replace" },
              { label: "清除凭据", value: "clear" },
            ]}
          />
        </Form.Item>
        {auth === "replace" && (
          <>
            {server?.hasCredentials && (
              <Alert
                type="warning"
                title="保存将替换全部凭据，包括原地址中的查询串。"
              />
            )}
            {local ? (
              <Form.Item>
                <Pairs name="secretEnv" label="敏感环境变量" />
              </Form.Item>
            ) : (
              <>
                <Form.Item label="Bearer 令牌" name="token">
                  <Input
                    type="password"
                    autoComplete="new-password"
                    placeholder="可选"
                  />
                </Form.Item>
                <Form.Item>
                  <Pairs name="headers" label="自定义请求头" />
                </Form.Item>
              </>
            )}
          </>
        )}
        {createOrUpdateServer.error && (
          <Alert
            showIcon
            type="error"
            title={createOrUpdateServer.error.message}
          />
        )}
        <Flex justify="end" gap="small">
          <Button onClick={onClose}>取消</Button>
          <Button
            loading={createOrUpdateServer.isPending}
            type="primary"
            htmlType="submit"
          >
            保存服务
          </Button>
        </Flex>
      </Form>
    </Modal>
  );
}
