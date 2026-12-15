package codeview

import "testing"

func TestJavaDeclarations(t *testing.T) {
	for _, tc := range []struct{ line, kind, name, signature string }{
		{"public final class Books<T> implements Store<T> {", "type", "Books", "public final class Books<T> implements Store<T>"},
		{"interface Reader extends AutoCloseable {", "type", "Reader", "interface Reader extends AutoCloseable"},
		{"public record Entry(String key) {}", "type", "Entry", "public record Entry(String key)"},
		{"@interface Tag {", "type", "Tag", "@interface Tag"},
		{"@Override public List<Book> all() { return store.all(); }", "method", "all", "public List<Book> all()"},
		{"String read(int page) throws IOException;", "method", "read", "String read(int page) throws IOException"},
		{"protected <T> T map(T value) {", "method", "map", "protected <T> T map(T value)"},
		{"@Inject private final BookStore store;", "field", "store", "private final BookStore store"},
		{"private static final String label = \"internal\";", "field", "label", "private static final String label"},
		{"import java. util .List;", "import", "java.util.List", "import java.util.List"},
		{"import static a.B.*;", "import", "a.B.*", "import static a.B.*"},
		{"Books.java", "file", "Books.java", "Books.java"},
	} {
		got := Java(tc.line)
		if got != (Declaration{tc.kind, tc.name, tc.signature}) {
			t.Errorf("%q => %+v", tc.line, got)
		}
	}
}

func TestIgnoreReferencesAndCalls(t *testing.T) {
	for _, line := range []string{"// public class Books {", "store.read();", "read();", "return read();", "new Books()", "public Books() {", "if (ready) {", "public void read(", "Class<?> c = Books.class;", "public class Books\nprivate int value;", "Book.java.bak"} {
		if got := Java(line); got.Kind != "" {
			t.Errorf("%q => %+v", line, got)
		}
	}
	if !ValidTarget("method", "getBook") || !ValidTarget("type", "书架") || !ValidTarget("file", "Books.java") {
		t.Fatal("rejected valid name")
	}
	for _, s := range []string{"Books.java()", "books.java.bak", "a/Books.java", "Books", "*.java"} {
		if ValidTarget("file", s) {
			t.Error(s)
		}
	}
}

func TestInterfaceOCR(t *testing.T) {
	for _, tc := range []struct {
		raw, signature string
		inferred       bool
	}{
		{"Optional<User> getUser();", "Optional<User> getUser()", false},
		{"Optional<User>getUser();", "Optional<User> getUser()", false},
		{"List<List<User>>findUsers(String name);", "List<List<User>> findUsers(String name)", false},
		{"User[]list();", "User[] list()", false},
		{"0ptional<User>getUser(J;", "Optional<User> getUser()", true},
		{"0ptional<User>getUser();", "Optional<User> getUser()", true},
		{"List<Item> getItems( J ;", "List<Item> getItems()", true},
		{"List<Item> getItems(J value);", "List<Item> getItems(J value)", false},
	} {
		d, inferred := OutlineLine(tc.raw)
		if d.Kind != "method" || d.Signature != tc.signature || inferred != tc.inferred {
			t.Errorf("%q: %+v %v", tc.raw, d, inferred)
		}
		if inferred && Java(tc.raw).Kind != "" {
			t.Errorf("guessed method used as strict evidence: %s", tc.raw)
		}
	}
	for _, line := range []string{"getUser(J;", "List<User>getUser(J", "return getUser(J;", "repo.getUser(J;", "List<User>getUser(J; run();", "// List<User>getUser(J;", "0ptional<User>getUser(J name;"} {
		if d, repaired := OutlineLine(line); repaired || d.Kind != "" {
			t.Errorf("false method: %s %+v", line, d)
		}
	}
}

func TestOCRDistanceLimits(t *testing.T) {
	for _, tc := range []struct {
		kind, want, got string
		raw, folded     int
	}{
		{"type", "ConformWidgetCountyInfoServiceImpl", "fonfornWidgetcountynfoSeviceInpl", 6, 3},
		{"type", "BookStore", "Bookstore", 1, 0},
		{"method", "loadOrder", "load0rder", 1, 0},
		{"file", "Invoice.java", "lnvoice.java", 1, 0},
		{"type", "OrderMapping", "OrderNapping", 1, 0},
		{"type", "OrderMapping", "OrderMaping", 1, 1},
	} {
		if d, ok := Candidate(tc.kind, tc.want, tc.got); !ok || d.Raw != tc.raw || d.Folded != tc.folded {
			t.Errorf("%s %+v %v", tc.got, d, ok)
		}
	}
	for _, tc := range [][2]string{{"Book", "B00k"}, {"Reader", "Read"}, {"DatabaseRecord", "DatabaseService"}, {"BookService", "BookServiceImpl"}, {"CommandQueue", "commanDquEue"}} {
		if _, ok := Candidate("type", tc[0], tc[1]); ok {
			t.Errorf("unexpected near match %q", tc)
		}
	}
}

func TestNumberedOutline(t *testing.T) {
	const line = "  42:    public class Example {"
	if d, inferred := OutlineLine(line); d.Kind != "type" || d.Name != "Example" || inferred {
		t.Fatal(d)
	}
	if Java(line).Kind != "" {
		t.Fatal("numbered listing became a navigation target")
	}
	for _, raw := range []string{"4:class Example {", "abc: class Example {", "3: // class Example {"} {
		if d, _ := OutlineLine(raw); d.Kind != "" {
			t.Fatal(d)
		}
	}
}
