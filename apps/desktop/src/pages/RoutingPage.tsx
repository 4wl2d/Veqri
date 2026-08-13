import { FolderTree, Mic2, Pencil, Plus } from "lucide-react";
import { type FormEvent, useMemo, useState } from "react";
import type { CommandPreset, CommandPresetDraft, Project, ProjectDraft } from "../api/types";
import { Badge, Button, EmptyState, PageHeader, Panel, Toggle } from "../components/ui";
import { useDesktop } from "../state/DesktopContext";

interface ProjectFormState {
  id: string | null;
  version: number | null;
  name: string;
  rootPath: string;
  aliases: string;
  agentIds: string;
  skillIds: string;
  promptPrefix: string;
  enabled: boolean;
}

interface PresetFormState {
  id: string | null;
  version: number | null;
  name: string;
  phrases: string;
  projectId: string;
  agentIds: string;
  skillIds: string;
  promptTemplate: string;
  enabled: boolean;
}

const newProject = (): ProjectFormState => ({
  id: null,
  version: null,
  name: "",
  rootPath: "",
  aliases: "",
  agentIds: "",
  skillIds: "",
  promptPrefix: "",
  enabled: true,
});

const newPreset = (projectId = ""): PresetFormState => ({
  id: null,
  version: null,
  name: "",
  phrases: "",
  projectId,
  agentIds: "",
  skillIds: "",
  promptTemplate: "{{prompt}}",
  enabled: true,
});

export function RoutingPage() {
  const { snapshot, busyAction, runAction } = useDesktop();
  const [projectForm, setProjectForm] = useState<ProjectFormState>(newProject);
  const [presetForm, setPresetForm] = useState<PresetFormState>(() => newPreset());
  const [projectError, setProjectError] = useState<string | null>(null);
  const [presetError, setPresetError] = useState<string | null>(null);
  const projectsById = useMemo(
    () => new Map(snapshot?.projects.map((project) => [project.id, project]) ?? []),
    [snapshot?.projects],
  );
  if (!snapshot) return null;

  const resetProjectForm = () => {
    setProjectForm(newProject());
    setProjectError(null);
  };
  const resetPresetForm = () => {
    setPresetForm(newPreset());
    setPresetError(null);
  };
  const editProject = (project: Project) => {
    setProjectForm({
      id: project.id,
      version: project.version,
      name: project.name,
      rootPath: project.root_path,
      aliases: project.aliases.join("\n"),
      agentIds: project.default_agent_ids.join("\n"),
      skillIds: project.default_skill_ids.join("\n"),
      promptPrefix: project.prompt_prefix,
      enabled: project.enabled,
    });
    setProjectError(null);
  };
  const editPreset = (preset: CommandPreset) => {
    setPresetForm({
      id: preset.id,
      version: preset.version,
      name: preset.name,
      phrases: preset.phrases.join("\n"),
      projectId: preset.project_id,
      agentIds: preset.agent_ids.join("\n"),
      skillIds: preset.skill_ids.join("\n"),
      promptTemplate: preset.prompt_template,
      enabled: preset.enabled,
    });
    setPresetError(null);
  };
  const saveProject = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!projectForm.name.trim() || !projectForm.rootPath.trim()) {
      setProjectError("Enter a project name and root path.");
      return;
    }
    const project: ProjectDraft = {
      ...(projectForm.id ? { id: projectForm.id } : {}),
      ...(projectForm.version !== null ? { version: projectForm.version } : {}),
      name: projectForm.name.trim(),
      root_path: projectForm.rootPath.trim(),
      aliases: parseList(projectForm.aliases),
      default_agent_ids: parseList(projectForm.agentIds),
      default_skill_ids: parseList(projectForm.skillIds),
      prompt_prefix: projectForm.promptPrefix.trim(),
      enabled: projectForm.enabled,
    };
    setProjectError(null);
    const response = await runAction({ type: "project.save", project }, "save project");
    if (response) resetProjectForm();
  };
  const savePreset = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const phrases = parseList(presetForm.phrases);
    if (!presetForm.name.trim() || phrases.length === 0 || !presetForm.promptTemplate.trim()) {
      setPresetError("Enter a command name, at least one phrase, and a prompt template.");
      return;
    }
    if (!presetForm.promptTemplate.includes("{{prompt}}")) {
      setPresetError("The prompt template must include {{prompt}} so Veqri can insert the spoken request.");
      return;
    }
    const preset: CommandPresetDraft = {
      ...(presetForm.id ? { id: presetForm.id } : {}),
      ...(presetForm.version !== null ? { version: presetForm.version } : {}),
      name: presetForm.name.trim(),
      phrases,
      project_id: presetForm.projectId,
      agent_ids: parseList(presetForm.agentIds),
      skill_ids: parseList(presetForm.skillIds),
      prompt_template: presetForm.promptTemplate.trim(),
      enabled: presetForm.enabled,
    };
    setPresetError(null);
    const response = await runAction({ type: "command_preset.save", preset }, "save voice command");
    if (response) resetPresetForm();
  };

  return (
    <>
      <PageHeader
        eyebrow="Voice routing"
        title="Projects & commands"
        description="Register local workspaces, then map natural voice phrases to the agent application, skills, and prompt Veqri should use. Core remains responsible for matching and dispatch."
        actions={<div className="page-actions">
          <Button icon={<Plus size={15} />} onClick={resetProjectForm}>New project</Button>
          <Button icon={<Mic2 size={15} />} onClick={resetPresetForm}>New voice command</Button>
        </div>}
      />

      <section className="routing-section" aria-labelledby="routing-projects-title">
        <div className="section-heading">
          <div><h2 id="routing-projects-title">Projects</h2><p>Known folders and their default execution context.</p></div>
        </div>
        <div className="routing-grid">
          <Panel title="Configured projects" description={`${snapshot.projects.length} project${snapshot.projects.length === 1 ? "" : "s"} available to Core`}>
            {snapshot.projects.length === 0 ? (
              <EmptyState title="No projects yet" description="Create a project to give voice commands a safe workspace boundary." />
            ) : (
              <div className="routing-entity-list">
                {snapshot.projects.map((project) => (
                  <article className={`routing-entity ${project.enabled ? "" : "is-disabled"}`} key={project.id}>
                    <span className="routing-entity__icon" aria-hidden="true"><FolderTree size={18} /></span>
                    <div className="routing-entity__body">
                      <div className="routing-entity__title"><h3>{project.name}</h3><Badge value={project.enabled ? "enabled" : "disabled"} /></div>
                      <code>{project.root_path}</code>
                      <p>{project.aliases.length ? `Aliases: ${project.aliases.join(", ")}` : "No voice aliases"}</p>
                      <RoutingTags label="Agents" values={project.default_agent_ids} />
                      <RoutingTags label="Skills" values={project.default_skill_ids} />
                    </div>
                    <Button aria-label={`Edit project ${project.name}`} icon={<Pencil size={14} />} onClick={() => editProject(project)}>Edit</Button>
                  </article>
                ))}
              </div>
            )}
          </Panel>

          <Panel title={projectForm.id ? "Edit project" : "Create project"} description="Comma- or newline-separated values are normalized before saving">
            <form className="routing-form" aria-label={projectForm.id ? `Edit project ${projectForm.name}` : "Create project"} onSubmit={(event) => void saveProject(event)}>
              <div className="routing-form__row">
                <label className="field"><span>Project name</span><input required value={projectForm.name} onChange={(event) => setProjectForm({ ...projectForm, name: event.target.value })} placeholder="Veqri" /></label>
                <label className="field"><span>Root path</span><input required value={projectForm.rootPath} onChange={(event) => setProjectForm({ ...projectForm, rootPath: event.target.value })} placeholder="/Users/me/Code/veqri" spellCheck={false} /></label>
              </div>
              <label className="field"><span>Voice aliases</span><textarea aria-label="Voice aliases" aria-describedby="project-aliases-help" rows={2} value={projectForm.aliases} onChange={(event) => setProjectForm({ ...projectForm, aliases: event.target.value })} placeholder={"veqri\nоркестратор"} /><small id="project-aliases-help">Names you may say instead of the canonical project name.</small></label>
              <div className="routing-form__row">
                <label className="field"><span>Default agent IDs</span><textarea rows={2} value={projectForm.agentIds} onChange={(event) => setProjectForm({ ...projectForm, agentIds: event.target.value })} placeholder="agent-coding" spellCheck={false} /></label>
                <label className="field"><span>Default skill IDs</span><textarea rows={2} value={projectForm.skillIds} onChange={(event) => setProjectForm({ ...projectForm, skillIds: event.target.value })} placeholder="dev-knowledge" spellCheck={false} /></label>
              </div>
              <label className="field"><span>Prompt prefix</span><textarea rows={4} value={projectForm.promptPrefix} onChange={(event) => setProjectForm({ ...projectForm, promptPrefix: event.target.value })} placeholder="Instructions that apply to every task in this project." /></label>
              <Toggle checked={projectForm.enabled} onChange={(enabled) => setProjectForm({ ...projectForm, enabled })} label="Project enabled" description="Disabled projects remain saved but cannot be selected by voice routing." />
              {projectError ? <p className="form-error" role="alert">{projectError}</p> : null}
              <div className="routing-form__actions">
                <Button type="button" onClick={resetProjectForm} disabled={busyAction !== null}>Clear</Button>
                <Button type="submit" variant="primary" disabled={busyAction !== null}>{projectForm.id ? "Update project" : "Save project"}</Button>
              </div>
            </form>
          </Panel>
        </div>
      </section>

      <section className="routing-section" aria-labelledby="routing-commands-title">
        <div className="section-heading">
          <div><h2 id="routing-commands-title">Voice commands</h2><p>Reusable routes that enrich a spoken request before dispatch.</p></div>
        </div>
        <div className="routing-grid">
          <Panel title="Command presets" description={`${snapshot.command_presets.length} phrase route${snapshot.command_presets.length === 1 ? "" : "s"} configured`}>
            {snapshot.command_presets.length === 0 ? (
              <EmptyState title="No voice commands yet" description="Create a command after registering at least one project." />
            ) : (
              <div className="routing-entity-list">
                {snapshot.command_presets.map((preset) => {
                  const project = projectsById.get(preset.project_id);
                  return (
                    <article className={`routing-entity ${preset.enabled ? "" : "is-disabled"}`} key={preset.id}>
                      <span className="routing-entity__icon" aria-hidden="true"><Mic2 size={18} /></span>
                      <div className="routing-entity__body">
                        <div className="routing-entity__title"><h3>{preset.name}</h3><Badge value={preset.enabled ? "enabled" : "disabled"} /></div>
                        <p className="routing-phrases">“{preset.phrases.join("” · “")}”</p>
                      <p>Project: <strong>{project?.name ?? (preset.project_id || "No project")}</strong></p>
                        <RoutingTags label="Agents" values={preset.agent_ids} />
                        <RoutingTags label="Skills" values={preset.skill_ids} />
                      </div>
                      <Button aria-label={`Edit voice command ${preset.name}`} icon={<Pencil size={14} />} onClick={() => editPreset(preset)}>Edit</Button>
                    </article>
                  );
                })}
              </div>
            )}
          </Panel>

          <Panel title={presetForm.id ? "Edit voice command" : "Create voice command"} description="The longest matching enabled phrase selects this route">
              <form className="routing-form" aria-label={presetForm.id ? `Edit voice command ${presetForm.name}` : "Create voice command"} onSubmit={(event) => void savePreset(event)}>
                <div className="routing-form__row">
                  <label className="field"><span>Command name</span><input required value={presetForm.name} onChange={(event) => setPresetForm({ ...presetForm, name: event.target.value })} placeholder="Codex in Veqri" /></label>
                  <label className="field"><span>Project</span><select aria-label="Project" aria-describedby="command-project-help" value={presetForm.projectId} onChange={(event) => setPresetForm({ ...presetForm, projectId: event.target.value })}><option value="">No project</option>{snapshot.projects.map((project) => <option key={project.id} value={project.id}>{project.name}{project.enabled ? "" : " (disabled)"}</option>)}</select><small id="command-project-help">Optional. Leave empty for app- or skill-only commands.</small></label>
                </div>
                <label className="field"><span>Voice phrases</span><textarea required aria-label="Voice phrases" aria-describedby="voice-phrases-help" rows={3} value={presetForm.phrases} onChange={(event) => setPresetForm({ ...presetForm, phrases: event.target.value })} placeholder={"используй Codex в проекте Veqri\nзапусти Codex для Veqri"} /><small id="voice-phrases-help">One phrase per line, or separate phrases with commas.</small></label>
                <div className="routing-form__row">
                  <label className="field"><span>Agent IDs</span><textarea rows={2} value={presetForm.agentIds} onChange={(event) => setPresetForm({ ...presetForm, agentIds: event.target.value })} placeholder="agent-coding" spellCheck={false} /></label>
                  <label className="field"><span>Skill IDs</span><textarea rows={2} value={presetForm.skillIds} onChange={(event) => setPresetForm({ ...presetForm, skillIds: event.target.value })} placeholder="dev-knowledge" spellCheck={false} /></label>
                </div>
                <label className="field"><span>Prompt template</span><textarea required aria-label="Prompt template" rows={6} value={presetForm.promptTemplate} onChange={(event) => setPresetForm({ ...presetForm, promptTemplate: event.target.value })} aria-describedby="prompt-template-help" spellCheck={false} /><small id="prompt-template-help">Required: <code>{"{{prompt}}"}</code>. Optional: <code>{"{{project}}"}</code>, <code>{"{{workspace}}"}</code>, and <code>{"{{skills}}"}</code>.</small></label>
                <Toggle checked={presetForm.enabled} onChange={(enabled) => setPresetForm({ ...presetForm, enabled })} label="Voice command enabled" description="Disabled commands remain editable but do not match speech." />
                {presetError ? <p className="form-error" role="alert">{presetError}</p> : null}
                <div className="routing-form__actions">
                  <Button type="button" onClick={resetPresetForm} disabled={busyAction !== null}>Clear</Button>
                  <Button type="submit" variant="primary" disabled={busyAction !== null}>{presetForm.id ? "Update voice command" : "Save voice command"}</Button>
                </div>
              </form>
          </Panel>
        </div>
      </section>
    </>
  );
}

function RoutingTags({ label, values }: { label: string; values: string[] }) {
  return (
    <div className="routing-tags">
      <span>{label}</span>
      {values.length ? values.map((value) => <code key={value}>{value}</code>) : <small>project defaults</small>}
    </div>
  );
}

function parseList(value: string): string[] {
  return Array.from(new Set(value.split(/[,\n]/u).map((item) => item.trim()).filter(Boolean)));
}
