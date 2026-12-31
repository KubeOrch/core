package template

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"
)

var (
	globalRegistry     *Registry
	globalRegistryOnce sync.Once
)

// TemplateParameter represents a parameter in a template
type TemplateParameter struct {
	Name        string            `yaml:"name" json:"name"`
	Label       string            `yaml:"label" json:"label"`
	Description string            `yaml:"description" json:"description"`
	Type        string            `yaml:"type" json:"type"` // string, number, boolean, select, object, array
	Required    bool              `yaml:"required" json:"required"`
	Default     interface{}       `yaml:"default,omitempty" json:"default,omitempty"`
	Options     []ParameterOption `yaml:"options,omitempty" json:"options,omitempty"`
	Min         *int              `yaml:"min,omitempty" json:"min,omitempty"`
	Max         *int              `yaml:"max,omitempty" json:"max,omitempty"`
}

// ParameterOption represents a select option
type ParameterOption struct {
	Value string `yaml:"value" json:"value"`
	Label string `yaml:"label" json:"label"`
}

// TemplateMetadata contains information about a template
type TemplateMetadata struct {
	ID             string              `yaml:"id" json:"id"`
	Name           string              `yaml:"name" json:"name"`
	DisplayName    string              `yaml:"displayName" json:"displayName"`
	Category       string              `yaml:"category" json:"category"` // core, storage, networking, security, etc.
	Description    string              `yaml:"description" json:"description"`
	Icon           string              `yaml:"icon" json:"icon"`
	Version        string              `yaml:"version" json:"version"`
	Tags           []string            `yaml:"tags" json:"tags"`
	UsageFrequency string              `yaml:"usageFrequency" json:"usageFrequency"` // very-high, high, medium, low
	Difficulty     string              `yaml:"difficulty" json:"difficulty"`         // easy, medium, hard
	Dependencies   []string            `yaml:"dependencies" json:"dependencies"`     // IDs of templates this depends on
	Parameters     []TemplateParameter `yaml:"parameters" json:"parameters"`
	// Plugin-specific fields
	IsPlugin bool   `yaml:"isPlugin,omitempty" json:"isPlugin,omitempty"` // true if this template is from a plugin
	PluginID string `yaml:"pluginId,omitempty" json:"pluginId,omitempty"` // ID of the source plugin
}

// Registry manages template metadata
type Registry struct {
	templatesDir string
	templates    map[string]*TemplateMetadata
}

// NewRegistry creates a new template registry
func NewRegistry(templatesDir string) *Registry {
	return &Registry{
		templatesDir: templatesDir,
		templates:    make(map[string]*TemplateMetadata),
	}
}

// LoadTemplates loads all template metadata from the templates directory
func (r *Registry) LoadTemplates() error {
	logrus.Infof("Loading templates from directory: %s", r.templatesDir)

	sources := make(map[string]string)
	var loadErrors []string

	// Walk through templates directory
	err := filepath.Walk(r.templatesDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			logrus.Errorf("Error walking path %s: %v", path, err)
			return err
		}

		// Look for metadata.yaml files
		if !info.IsDir() && info.Name() == "metadata.yaml" {
			logrus.Debugf("Found metadata file: %s", path)
			metadata, err := r.loadMetadataFile(path)
			if err != nil {
				return fmt.Errorf("failed to load metadata from %s: %w", path, err)
			}
			if strings.TrimSpace(metadata.ID) == "" {
				loadErrors = append(loadErrors, fmt.Sprintf("template metadata %s is missing an id", path))
				return nil
			}
			if existingPath, exists := sources[metadata.ID]; exists {
				loadErrors = append(loadErrors, fmt.Sprintf("duplicate template id %q in %s and %s", metadata.ID, existingPath, path))
				return nil
			}
			sources[metadata.ID] = path
			r.templates[metadata.ID] = metadata
			logrus.Infof("Loaded template: %s (%s)", metadata.DisplayName, metadata.ID)
		}

		return nil
	})
	logrus.Infof("Loaded %d templates total", len(r.templates))
	if len(loadErrors) == 0 {
		return err
	}
	idErr := errors.New(strings.Join(loadErrors, "\n"))
	if err != nil {
		return errors.Join(idErr, err)
	}
	return idErr
}

// loadMetadataFile loads a single metadata file
func (r *Registry) loadMetadataFile(path string) (*TemplateMetadata, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var metadata TemplateMetadata
	if err := yaml.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}

	return &metadata, nil
}

// GetTemplate returns metadata for a specific template
func (r *Registry) GetTemplate(id string) (*TemplateMetadata, error) {
	template, exists := r.templates[id]
	if !exists {
		return nil, fmt.Errorf("template not found: %s", id)
	}
	return template, nil
}

var usageFrequencyOrder = map[string]int{
	"very-high": 0,
	"high":      1,
	"medium":    2,
	"low":       3,
}

func templateSortKey(t *TemplateMetadata) string {
	if name := strings.ToLower(strings.TrimSpace(t.DisplayName)); name != "" {
		return name
	}
	if name := strings.ToLower(strings.TrimSpace(t.Name)); name != "" {
		return name
	}
	return strings.ToLower(t.ID)
}

func sortTemplates(templates []*TemplateMetadata) {
	sort.SliceStable(templates, func(i, j int) bool {
		left, right := templates[i], templates[j]
		leftRank, leftKnown := usageFrequencyOrder[left.UsageFrequency]
		rightRank, rightKnown := usageFrequencyOrder[right.UsageFrequency]
		if !leftKnown {
			leftRank = len(usageFrequencyOrder)
		}
		if !rightKnown {
			rightRank = len(usageFrequencyOrder)
		}
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		leftKey, rightKey := templateSortKey(left), templateSortKey(right)
		if leftKey != rightKey {
			return leftKey < rightKey
		}
		return left.ID < right.ID
	})
}

// GetAllTemplates returns all registered templates
func (r *Registry) GetAllTemplates() []*TemplateMetadata {
	templates := make([]*TemplateMetadata, 0, len(r.templates))
	for _, t := range r.templates {
		templates = append(templates, t)
	}
	sortTemplates(templates)
	return templates
}

// GetTemplatesByCategory returns templates filtered by category
func (r *Registry) GetTemplatesByCategory(category string) []*TemplateMetadata {
	templates := make([]*TemplateMetadata, 0)
	for _, t := range r.GetAllTemplates() {
		if t.Category == category {
			templates = append(templates, t)
		}
	}
	return templates
}

// GetTemplatesByTag returns templates filtered by tag
func (r *Registry) GetTemplatesByTag(tag string) []*TemplateMetadata {
	templates := make([]*TemplateMetadata, 0)
	for _, t := range r.GetAllTemplates() {
		for _, tTag := range t.Tags {
			if tTag == tag {
				templates = append(templates, t)
				break
			}
		}
	}
	return templates
}

// InitializeGlobalRegistry initializes the global template registry
// This should be called once at application startup
func InitializeGlobalRegistry(templatesDir string) error {
	var initErr error
	globalRegistryOnce.Do(func() {
		globalRegistry = NewRegistry(templatesDir)
		initErr = globalRegistry.LoadTemplates()
	})
	return initErr
}

// GetGlobalRegistry returns the global template registry instance
// Returns nil if not initialized
func GetGlobalRegistry() *Registry {
	return globalRegistry
}
