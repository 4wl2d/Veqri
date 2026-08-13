import { describe, expect, it } from "vitest";
import { MockCoreGateway } from "./mockGateway";

describe("deterministic mock gateway", () => {
  it("applies an approval exactly once and resumes the task", async () => {
    const gateway = new MockCoreGateway({ latencyMs: 0 });
    await expect(gateway.performAction({ type: "approval.resolve", approval_id: "approval-tests", decision: "approved" })).resolves.toMatchObject({
      accepted: true,
      request_id: "mock-request-1",
      revision: 43,
    });
    const snapshot = await gateway.loadSnapshot();
    expect(snapshot.approvals.find((item) => item.id === "approval-tests")?.status).toBe("approved");
    expect(snapshot.tasks.find((item) => item.id === "task-tests")?.status).toBe("RUNNING");
    await expect(gateway.performAction({ type: "approval.resolve", approval_id: "approval-tests", decision: "approved" })).rejects.toMatchObject({ status: 409 });
  });

  it("creates repeatable backup metadata and records action history", async () => {
    const gateway = new MockCoreGateway({ latencyMs: 0 });
    const response = await gateway.performAction({ type: "backup.create" });
    const snapshot = await gateway.loadSnapshot();
    expect(response.artifact_path).toBe("~/Backups/Veqri/veqri-manual-2026-07-12.db");
    expect(snapshot.diagnostics.storage.backup_count).toBe(5);
    expect(gateway.actionHistory).toEqual([{ type: "backup.create" }]);
  });

  it("reprioritizes active tasks and dismisses only terminal tasks", async () => {
    const gateway = new MockCoreGateway({ latencyMs: 0 });
    await gateway.performAction({ type: "task.reprioritize", task_id: "task-release", priority: 70 });
    await expect(gateway.performAction({ type: "task.dismiss", task_id: "task-release" })).rejects.toMatchObject({ status: 409 });
    await gateway.performAction({ type: "task.dismiss", task_id: "task-index" });
    const snapshot = await gateway.loadSnapshot();
    expect(snapshot.tasks.find((task) => task.id === "task-release")?.priority).toBe(70);
    expect(snapshot.tasks.some((task) => task.id === "task-index")).toBe(false);
  });

  it("creates and version-checks projects and voice command presets", async () => {
    const gateway = new MockCoreGateway({ latencyMs: 0 });
    await gateway.performAction({
      type: "project.save",
      project: {
        name: "Mobile",
        root_path: "/Users/me/Code/mobile",
        aliases: [" mobile ", "app", "mobile"],
        default_agent_ids: ["agent-coding"],
        default_skill_ids: ["android-cli"],
        prompt_prefix: " Keep changes scoped. ",
        enabled: true,
      },
    });
    let snapshot = await gateway.loadSnapshot();
    const project = snapshot.projects.find((item) => item.name === "Mobile");
    expect(project).toMatchObject({ aliases: ["mobile", "app"], prompt_prefix: "Keep changes scoped.", version: 1 });

    await gateway.performAction({
      type: "command_preset.save",
      preset: {
        name: "Grok mobile",
        phrases: ["запусти Grok", "запусти Grok"],
        project_id: project!.id,
        agent_ids: ["agent-grok"],
        skill_ids: [],
        prompt_template: "{{prompt}} in {{workspace}}",
        enabled: true,
      },
    });
    snapshot = await gateway.loadSnapshot();
    expect(snapshot.command_presets.find((item) => item.name === "Grok mobile")).toMatchObject({
      phrases: ["запусти Grok"],
      project_id: project!.id,
      version: 1,
    });
    await expect(gateway.performAction({
      type: "command_preset.save",
      preset: {
        name: "Codex review",
        phrases: ["проверь через Codex"],
        project_id: "",
        agent_ids: ["agent-coding"],
        skill_ids: ["review"],
        prompt_template: "{{prompt}}",
        enabled: true,
      },
    })).resolves.toMatchObject({ accepted: true });

    await gateway.performAction({
      type: "project.save",
      project: {
        id: project!.id,
        version: 1,
        name: "Mobile app",
        root_path: project!.root_path,
        aliases: project!.aliases,
        default_agent_ids: project!.default_agent_ids,
        default_skill_ids: project!.default_skill_ids,
        prompt_prefix: project!.prompt_prefix,
        enabled: false,
      },
    });
    snapshot = await gateway.loadSnapshot();
    expect(snapshot.projects.find((item) => item.id === project!.id)).toMatchObject({ name: "Mobile app", enabled: false, version: 2 });
    await expect(gateway.performAction({
      type: "project.save",
      project: { ...project!, name: "Stale update", version: 1 },
    })).rejects.toMatchObject({ status: 409 });
  });

  it("requires id and version together for routing updates", async () => {
    const gateway = new MockCoreGateway({ latencyMs: 0 });
    await expect(gateway.performAction({
      type: "project.save",
      project: {
        id: "caller-selected-id",
        name: "Invalid create",
        root_path: "/tmp/project",
        aliases: [],
        default_agent_ids: [],
        default_skill_ids: [],
        prompt_prefix: "",
        enabled: true,
      },
    })).rejects.toMatchObject({ status: 400 });
    await expect(gateway.performAction({
      type: "command_preset.save",
      preset: {
        version: 1,
        name: "Invalid update",
        phrases: ["invalid"],
        project_id: "",
        agent_ids: [],
        skill_ids: [],
        prompt_template: "{{prompt}}",
        enabled: true,
      },
    })).rejects.toMatchObject({ status: 400 });
  });
});
