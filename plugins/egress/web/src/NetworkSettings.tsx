import {
  ProxyMode,
  type GetSettingsResponse,
  type TestConnectionRequestJson,
  type UpdateSettingsRequestJson,
} from "@qisheng/proto/egress/v1/egress_pb";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Alert,
  Button,
  Checkbox,
  Descriptions,
  Divider,
  Form,
  Input,
  Select,
  Space,
  Spin,
} from "antd";
import { getSettings, testConnection, updateSettings } from "./network.api";

const settingsKey = ["egress", "settings"] as const;
const modes = [
  { value: "PROXY_MODE_SYSTEM", label: "跟随系统", mode: ProxyMode.SYSTEM },
  { value: "PROXY_MODE_MANUAL", label: "手动代理", mode: ProxyMode.MANUAL },
  { value: "PROXY_MODE_DIRECT", label: "直连", mode: ProxyMode.DIRECT },
] as const;

type SettingsFields = UpdateSettingsRequestJson & { clearPassword: boolean };

export function NetworkSettings() {
  const settings = useQuery({
    queryKey: settingsKey,
    queryFn: ({ signal }) => getSettings(signal),
  });
  if (!settings.data) {
    return settings.isPending ? (
      <Spin aria-label="加载网络设置" />
    ) : (
      <Alert
        type="error"
        showIcon
        title={settings.error?.message ?? "无法读取网络设置"}
        action={<Button onClick={() => void settings.refetch()}>重试</Button>}
      />
    );
  }
  return (
    <>
      <ProxySettings settings={settings.data} />
      <Divider />
      <ConnectionTest />
    </>
  );
}

function ProxySettings({ settings }: { settings: GetSettingsResponse }) {
  const [form] = Form.useForm<SettingsFields>();
  const mode = Form.useWatch("mode", form);
  const clearPassword = Form.useWatch("clearPassword", form);
  const systemProxy = settings.systemProxy;
  const queryClient = useQueryClient();
  const save = useMutation({
    mutationFn: () => {
      // 密码只在表单中短暂存在，不放入共享的 mutation 缓存。
      const { clearPassword, proxyPassword, ...values } = form.getFieldsValue();
      return updateSettings({
        ...values,
        proxyPassword: clearPassword ? "" : proxyPassword || undefined,
      });
    },
    onSuccess: async () => {
      form.setFieldsValue({ proxyPassword: "", clearPassword: false });
      await queryClient.invalidateQueries({ queryKey: settingsKey });
    },
  });

  return (
    <Form<SettingsFields>
      form={form}
      layout="vertical"
      disabled={save.isPending}
      initialValues={{
        mode: modes.find(({ mode }) => mode === settings.mode)?.value,
        proxyAddress: settings.proxyAddress,
        proxyUsername: settings.proxyUsername,
        exceptions: settings.exceptions,
        clearPassword: false,
      }}
      onValuesChange={() => {
        if (save.isSuccess || save.isError) save.reset();
      }}
      onFinish={() => save.mutate()}
    >
      <Form.Item label="代理模式" name="mode">
        <Select options={[...modes]} />
      </Form.Item>
      {mode === "PROXY_MODE_SYSTEM" && (
        <Form.Item>
          {systemProxy ? (
            <Descriptions
              column={1}
              size="small"
              items={[
                {
                  key: "pac",
                  label: "系统 PAC 地址",
                  children: systemProxy.pacUrl || "未配置",
                },
                {
                  key: "proxy",
                  label: "系统手动代理",
                  children:
                    systemProxy.httpProxyAddress ===
                    systemProxy.httpsProxyAddress
                      ? systemProxy.httpProxyAddress || "未配置"
                      : `HTTP ${systemProxy.httpProxyAddress || "未配置"}；HTTPS ${systemProxy.httpsProxyAddress || "未配置"}`,
                },
              ]}
            />
          ) : (
            <span>无法读取系统代理配置</span>
          )}
        </Form.Item>
      )}
      <div hidden={mode !== "PROXY_MODE_MANUAL"}>
        <Form.Item
          label="代理地址"
          name="proxyAddress"
          extra="支持 HTTP、HTTPS 和 SOCKS5，请填写端口。"
        >
          <Input placeholder="http://127.0.0.1:7890" />
        </Form.Item>
        <Form.Item label="代理用户名" name="proxyUsername">
          <Input autoComplete="off" />
        </Form.Item>
        <Form.Item label="代理密码" name="proxyPassword">
          <Input.Password
            disabled={clearPassword}
            autoComplete="new-password"
            placeholder={
              settings.hasProxyPassword ? "已保存，留空保留" : "选填"
            }
          />
        </Form.Item>
        <Form.Item
          name="clearPassword"
          valuePropName="checked"
          hidden={!settings.hasProxyPassword}
        >
          <Checkbox>清除已保存的密码</Checkbox>
        </Form.Item>
      </div>
      <Form.Item
        label="例外列表"
        name="exceptions"
        extra="用逗号、空格或换行分隔。域名包含其子域名，可指定端口；* 表示全部直连。网段条目不生效。"
      >
        <Input.TextArea rows={3} placeholder="example.com, *.example.cn:443" />
      </Form.Item>
      <Space wrap>
        <Button type="primary" htmlType="submit" loading={save.isPending}>
          保存网络设置
        </Button>
        {save.isSuccess && <span role="status">已保存</span>}
      </Space>
      {save.error && <Alert type="error" showIcon title={save.error.message} />}
    </Form>
  );
}

function ConnectionTest() {
  const test = useMutation({ mutationFn: testConnection });
  return (
    <Form<TestConnectionRequestJson>
      layout="vertical"
      onFinish={(target) => test.mutate(target)}
      onValuesChange={() => {
        if (test.isSuccess || test.isError) test.reset();
      }}
    >
      <Form.Item
        label="测试网址"
        name="url"
        extra="使用已保存的设置测试首跳连接。"
        rules={[{ required: true, message: "请输入测试网址" }]}
      >
        <Input placeholder="https://example.com" disabled={test.isPending} />
      </Form.Item>
      <Button htmlType="submit" loading={test.isPending}>
        测试连接
      </Button>
      {test.error && <Alert type="error" showIcon title={test.error.message} />}
      {test.data && (
        <Alert
          type={test.data.reachable ? "success" : "warning"}
          showIcon
          title={
            (test.data.proxyResponseUnconfirmed
              ? "代理已响应，无法确认目标连通"
              : test.data.reachable
                ? "可连通"
                : "无法连通") +
            (test.data.statusCode ? `（HTTP ${test.data.statusCode}）` : "")
          }
          description={
            test.data.proxyAddress ? `代理 ${test.data.proxyAddress}` : "直连"
          }
        />
      )}
    </Form>
  );
}
