// com.truvity:pdf — the Kotlin/JVM client of the PDF service: protobuf-java
// messages with their Kotlin DSL, and the connect-kotlin client, all generated
// from proto/ (src/gen, committed; `just proto` regenerates it). Versions are
// those of an existing production client of this service: connect-kotlin 0.7.4 with
// protobuf 3.25.3 (protoc 25).
import org.jetbrains.kotlin.gradle.dsl.JvmTarget
import org.jetbrains.kotlin.gradle.dsl.KotlinVersion

plugins {
    kotlin("jvm") version "2.1.21"
    `maven-publish`
}

group = "com.truvity"
// The release workflow passes the version of the tag (-PreleaseVersion=1.2.3).
version = (findProperty("releaseVersion") as String?)
    ?: System.getenv("RELEASE_VERSION")?.takeIf { it.isNotBlank() }
    ?: "0.0.0-SNAPSHOT"

repositories {
    mavenCentral()
}

// Every resolved version is in gradle.lockfile; `gradle dependencies --write-locks`
// rewrites it after a dependency change.
dependencyLocking {
    lockAllConfigurations()
}

val connectKotlin = "0.7.4"
val protobuf = "3.25.3"

dependencies {
    api("com.connectrpc:connect-kotlin-okhttp:$connectKotlin")
    api("com.connectrpc:connect-kotlin-google-java-ext:$connectKotlin")
    api("com.google.protobuf:protobuf-kotlin:$protobuf")
    // connect-kotlin asks for protobuf-java 4.x; the generated code is protoc 25's
    // (protobuf-java 3.25), so keep 3.25.3 (as that client does).
    api("com.google.protobuf:protobuf-java") { version { strictly(protobuf) } }
    api("com.google.protobuf:protobuf-java-util") { version { strictly(protobuf) } }

    testImplementation(kotlin("test"))
    testImplementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.10.2")
}

sourceSets {
    main {
        java.srcDir("src/gen/java")
        kotlin.srcDir("src/gen/kotlin")
    }
}

java {
    withSourcesJar()
}

// Java 17 bytecode, whatever JDK builds it.
tasks.withType<JavaCompile>().configureEach { options.release = 17 }

// The compiler is the Kotlin of connect-kotlin (2.1), whose stdlib this library
// brings along; the language and API level stay at 1.9, so a consumer built with
// Kotlin 1.9 or 2.x reads the classes (an existing consumer is on 1.9).
kotlin {
    compilerOptions {
        jvmTarget = JvmTarget.JVM_17
        languageVersion = KotlinVersion.KOTLIN_1_9
        apiVersion = KotlinVersion.KOTLIN_1_9
    }
}

tasks.test {
    useJUnitPlatform()
    // The integration test runs when this is set (just clients-integration).
    environment("PDF_CLIENT_ENDPOINT", System.getenv("PDF_CLIENT_ENDPOINT") ?: "")
    testLogging { events("passed", "skipped", "failed") }
}

publishing {
    publications {
        create<MavenPublication>("maven") {
            from(components["java"])
            artifactId = "pdf"
            pom {
                name = "pdf"
                description = "Kotlin client for the PDF service (Connect over HTTP/1.1): protobuf messages and the connect-kotlin client."
                url = "https://github.com/truvity/pdf"
                licenses {
                    license {
                        name = "MIT License"
                        url = "https://opensource.org/license/mit"
                    }
                }
                scm {
                    url = "https://github.com/truvity/pdf"
                    connection = "scm:git:https://github.com/truvity/pdf.git"
                }
                developers {
                    developer {
                        name = "Truvity"
                        url = "https://github.com/truvity"
                    }
                }
            }
        }
    }
    repositories {
        // Temporary: GitHub Packages. The final home is Maven Central.
        maven {
            name = "GitHubPackages"
            url = uri("https://maven.pkg.github.com/truvity/pdf")
            credentials {
                username = System.getenv("GITHUB_ACTOR")
                password = System.getenv("GITHUB_TOKEN")
            }
        }
    }
}
